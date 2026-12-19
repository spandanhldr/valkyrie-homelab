// Linux-only privileged broker. No general command or Docker proxy endpoints.
package main

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "log"
    "net"
    "net/http"
    "os"
    "os/exec"
    "os/user"
    "strconv"
    "strings"
    "sync"
    "syscall"
    "time"
    "unicode/utf8"
)

const socketPath = "/run/valkyrie-agent/agent.sock"

type peerListener struct {
    *net.UnixListener
    uid uint32
}

// The kernel supplies peer credentials, not a client-controlled HTTP header.
func (l peerListener) Accept() (net.Conn, error) {
    for {
        c, err := l.AcceptUnix()
        if err != nil { return nil, err }
        raw, err := c.SyscallConn()
        var cred *syscall.Ucred
        if err == nil {
            err = raw.Control(func(fd uintptr) {
                cred, _ = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
            })
        }
        if err == nil && cred != nil && (cred.Uid == l.uid || cred.Uid == 0) { return &peerConn{Conn:c, uid:cred.Uid}, nil }
        c.Close()
    }
}

type peerConn struct {
    net.Conn
    uid uint32
}
type peerUIDKey struct{}

func connectionContext(ctx context.Context, conn net.Conn) context.Context {
    if peer, ok := conn.(*peerConn); ok {
        return context.WithValue(ctx, peerUIDKey{}, peer.uid)
    }
    return ctx
}
func isRootPeer(ctx context.Context) bool {
    uid, ok := ctx.Value(peerUIDKey{}).(uint32)
    return ok && uid == 0
}

// Only the trusted root installer can request these two fixed actions.
type powerController struct {
    mu sync.Mutex
    pending bool
    run func(context.Context, string) error
}

func runPower(ctx context.Context, action string) error {
    var path string
    switch action {
    case "reboot": path = "/sbin/reboot"
    case "poweroff": path = "/sbin/poweroff"
    default: return errors.New("invalid power action")
    }
    ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
    defer cancel()
    cmd := exec.CommandContext(ctx, path)
    cmd.Env = []string{"PATH=/sbin:/usr/sbin:/bin:/usr/bin", "LANG=C"}
    return cmd.Run()
}

func (p *powerController) serve(w http.ResponseWriter, r *http.Request) {
    if !isRootPeer(r.Context()) {
        jsonReply(w,403,map[string]bool{"ok":false}); return
    }
    if p == nil {
        jsonReply(w,503,map[string]bool{"ok":false}); return
    }
    if r.Method == "GET" {
        jsonReply(w,200,map[string]bool{"ok":true}); return
    }
    body, err := io.ReadAll(http.MaxBytesReader(w,r.Body,8))
    action := string(body)
    if err != nil || (action != "reboot" && action != "poweroff") {
        jsonReply(w,400,map[string]bool{"ok":false}); return
    }
    p.mu.Lock()
    if p.pending {
        p.mu.Unlock()
        jsonReply(w,409,map[string]bool{"ok":false}); return
    }
    p.pending = true
    p.mu.Unlock()
    if err := p.run(r.Context(),action); err != nil {
        log.Printf("Power action failed: %s",action)
        p.mu.Lock()
        p.pending = false
        p.mu.Unlock()
        jsonReply(w,500,map[string]bool{"ok":false}); return
    }
    log.Printf("Power action requested: %s",action)
    jsonReply(w,202,map[string]bool{"ok":true})
}

type binding struct {
    Host int `json:"host"`
    Guest int `json:"guest"`
    Proto string `json:"proto"`
}
type container struct {
    Name string `json:"name"`
    Image string `json:"image"`
    State string `json:"state"`
    Status string `json:"status"`
    Project string `json:"project"`
    Ports []binding `json:"ports"`
}
type dockerContainer struct {
    Names []string
    Image, State, Status string
    Labels map[string]string
    Ports []struct {
        PrivatePort, PublicPort int
        Type string
    }
}

func clip(s string, n int) string {
    if !utf8.ValidString(s) { return "" }
    r := []rune(s)
    if len(r) > n { return string(r[:n]) }
    return s
}

func sanitize(raw []dockerContainer) []container {
    result := make([]container, 0)
    if len(raw) > 200 { raw = raw[:200] }
    for _, c := range raw {
        if len(c.Names) == 0 { continue }
        name := clip(strings.TrimPrefix(c.Names[0], "/"), 80)
        if name == "" { continue }
        item := container{Name:name, Image:clip(c.Image,120), State:clip(c.State,20),
            Status:clip(c.Status,60), Project:clip(c.Labels["com.docker.compose.project"],60),
            Ports:make([]binding,0)}
        seen := map[binding]bool{}
        for _, p := range c.Ports {
            if p.PublicPort < 1 || p.PublicPort > 65535 || p.PrivatePort < 1 || p.PrivatePort > 65535 ||
                (p.Type != "tcp" && p.Type != "udp") { continue }
            b := binding{p.PublicPort,p.PrivatePort,p.Type}
            if !seen[b] && len(item.Ports)<12 { item.Ports=append(item.Ports,b); seen[b]=true }
        }
        result = append(result,item)
    }
    return result
}

func dockerClient() *http.Client {
    return &http.Client{Timeout:4*time.Second, CheckRedirect:func(*http.Request,[]*http.Request)error {
        return http.ErrUseLastResponse
    }, Transport:&http.Transport{
        DialContext:func(ctx context.Context, _, _ string)(net.Conn,error){
            return (&net.Dialer{Timeout:2*time.Second}).DialContext(ctx,"unix","/var/run/docker.sock")
        }, DisableKeepAlives:true,
    }}
}

func inventory(ctx context.Context, client *http.Client) ([]container,error) {
    // Fixed method, path and parameters. No inspect, exec, or arbitrary forwarding.
    req, err := http.NewRequestWithContext(ctx,"GET","http://docker/containers/json?all=1",nil)
    if err != nil { return nil,err }
    res, err := client.Do(req)
    if err != nil { return nil,err }
    defer res.Body.Close()
    if res.StatusCode != 200 { return nil,errors.New("Docker unavailable") }
    const limit = 4<<20
    body,err := io.ReadAll(io.LimitReader(res.Body,limit+1))
    if err != nil || len(body)>limit { return nil,errors.New("Docker response too large") }
    var raw []dockerContainer
    if err=json.Unmarshal(body,&raw); err != nil { return nil,err }
    return sanitize(raw),nil
}

type verifier struct {
    mu sync.Mutex
    attempts []time.Time
    check func(context.Context,[]byte)bool
}
func (v *verifier) verify(ctx context.Context, p []byte) bool {
    if len(p)<1 || len(p)>512 || bytes.ContainsAny(p,"\x00\r\n") || !utf8.Valid(p) { return false }
    if !v.mu.TryLock() { return false }
    defer v.mu.Unlock()
    now:=time.Now()
    recent:=v.attempts[:0]
    for _, t:=range v.attempts { if now.Sub(t)<time.Minute { recent=append(recent,t) } }
    v.attempts=recent
    if len(recent)>=5 { return false }
    v.attempts=append(v.attempts,now)
    ok:=v.check(ctx,p)
    log.Printf("PAM verification: success=%t",ok)
    return ok
}

func pam(ctx context.Context, password []byte) bool {
    ctx,cancel:=context.WithTimeout(ctx,12*time.Second)
    defer cancel()
    cmd:=exec.CommandContext(ctx,"/usr/bin/python3","-IB","/etc/valkyrie-install/auth.py")
    cmd.Env=[]string{"PATH=/usr/bin:/bin","LANG=C"}
    input:=append(append([]byte(nil),password...),'\n')
    defer clear(input)
    cmd.Stdin=bytes.NewReader(input)
    return cmd.Run()==nil
}

func jsonReply(w http.ResponseWriter, status int, v any) {
    w.Header().Set("Content-Type","application/json")
    w.Header().Set("Cache-Control","no-store")
    w.WriteHeader(status)
    _ = json.NewEncoder(w).Encode(v)
}

func handler(v *verifier, client *http.Client, power *powerController) http.Handler {
    // Exact allowlist; no prefix routing or user-controlled command arguments.
    return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
        if r.URL.RawQuery!="" || r.URL.RawPath!="" { http.NotFound(w,r); return }
        switch {
        case r.Method=="GET" && r.URL.Path=="/v1/health":
            jsonReply(w,200,map[string]any{"version":1,"ok":true})
        case r.Method=="GET" && r.URL.Path=="/v1/docker/containers":
            items,err:=inventory(r.Context(),client)
            if err!=nil { jsonReply(w,503,map[string]any{"available":false,"containers":[]container{}}); return }
            jsonReply(w,200,map[string]any{"available":true,"containers":items})
        case (r.Method=="POST" && r.URL.Path=="/internal/power") ||
            (r.Method=="GET" && r.URL.Path=="/internal/power/health"):
            power.serve(w,r)
        case r.Method=="POST" && r.URL.Path=="/internal/verify":
            p,err:=io.ReadAll(http.MaxBytesReader(w,r.Body,512))
            defer clear(p)
            if err!=nil { jsonReply(w,400,map[string]bool{"ok":false}); return }
            jsonReply(w,200,map[string]bool{"ok":v.verify(r.Context(),p)})
        default:
            http.NotFound(w,r)
        }
    })
}

func main() {
    if os.Geteuid()!=0 { log.Fatal("agent requires root") }
    account,err:=user.Lookup("valapi")
    if err!=nil { log.Fatal(err) }
    uid,err:=strconv.ParseUint(account.Uid,10,32)
    if err!=nil || uid==0 { log.Fatal("invalid API uid") }
    gid,err:=strconv.Atoi(account.Gid)
    if err!=nil || gid==0 { log.Fatal("invalid API gid") }
    if info,err:=os.Lstat(socketPath); err==nil {
        if info.Mode()&os.ModeSocket==0 { log.Fatal("refusing unexpected socket path") }
        if err=os.Remove(socketPath); err!=nil { log.Fatal(err) }
    } else if !os.IsNotExist(err) { log.Fatal(err) }
    syscall.Umask(0077)
    ln,err:=net.ListenUnix("unix",&net.UnixAddr{Name:socketPath,Net:"unix"})
    if err!=nil { log.Fatal(err) }
    defer ln.Close()
    if err=os.Chown(socketPath,0,gid); err!=nil { log.Fatal(err) }
    if err=os.Chmod(socketPath,0660); err!=nil { log.Fatal(err) }
    server:=&http.Server{Handler:handler(&verifier{check:pam},dockerClient(),&powerController{run:runPower}),ConnContext:connectionContext,ReadHeaderTimeout:3*time.Second,
        ReadTimeout:5*time.Second,WriteTimeout:20*time.Second,IdleTimeout:5*time.Second,MaxHeaderBytes:4096}
    log.Fatal(server.Serve(peerListener{ln,uint32(uid)}))
}

