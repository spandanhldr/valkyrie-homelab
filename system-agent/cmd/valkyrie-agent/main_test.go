package main

import (
    "context"
    "encoding/json"
    "errors"
    "net"
    "net/http"
    "net/http/httptest"
    "strings"
    "testing"
)

func TestNoGenericCommandsOrForwarding(t *testing.T) {
    h := handler(&verifier{check: func(context.Context, []byte) bool { t.Fatal("Unexpected PAM call"); return false }}, nil, nil)
    for _, req := range []struct{ method, path string }{
        {"POST","/v1/health"},{"POST","/v1/docker/containers"},{"GET","/v1/docker/containers?all=0"},
        {"POST","/v1/exec"},{"POST","/v1/system/reboot"},{"GET","/internal/verify"},{"GET","/containers/json"},
    } {
        w:=httptest.NewRecorder()
        h.ServeHTTP(w,httptest.NewRequest(req.method,req.path,nil))
        if w.Code!=404 { t.Fatalf("%s %s: got %d",req.method,req.path,w.Code) }
    }
}

func TestPAMLimits(t *testing.T) {
    calls:=0
    h:=handler(&verifier{check:func(_ context.Context,p []byte)bool{calls++;return string(p)=="test"}},nil,nil)
    for _,p:=range []string{"", "bad\n",strings.Repeat("x",513)} {
        w:=httptest.NewRecorder()
        h.ServeHTTP(w,httptest.NewRequest("POST","/internal/verify",strings.NewReader(p)))
        if strings.Contains(w.Body.String(),`"ok":true`){ t.Fatal("Invalid password allowed") }
    }
    for i:=0;i<6;i++{
        w:=httptest.NewRecorder()
        h.ServeHTTP(w,httptest.NewRequest("POST","/internal/verify",strings.NewReader("test")))
        if strings.Contains(w.Body.String(),`"ok":true`)!=(i<5){t.Fatal("Rate limit failed")}
    }
    if calls!=5{t.Fatalf("Unexpected PAM calls: %d",calls)}
}

func TestDockerSanitization(t *testing.T) {
    var raw []dockerContainer
    err:=json.Unmarshal([]byte(`[{"Names":["/hello"],"Image":"nginx","State":"running","Status":"Up","Labels":{"com.docker.compose.project":"example","secret":"do-not-leak"},"Mounts":[{"Source":"/secret"}],"Command":"do-not-leak","Ports":[{"PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":0,"PublicPort":8080,"Type":"tcp"}]}]`), &raw)
    if err!=nil{t.Fatal(err)}
    out:=sanitize(raw)
    body,_:=json.Marshal(out)
    if len(out)!=1||out[0].Name!="hello"||out[0].Project!="example"||len(out[0].Ports)!=1||strings.Contains(string(body),"secret")||strings.Contains(string(body),"do-not-leak"){t.Fatalf("Bad inventory: %s",body)}
}

func TestInventoryFixedRequest(t *testing.T) {
    s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
        if r.Method!="GET"||r.URL.RequestURI()!="/containers/json?all=1"{t.Errorf("Unexpected request %s %s",r.Method,r.URL)}
        w.Write([]byte("[]"))
    }))
    defer s.Close()
    // Redirect the fixed Docker transport in this test only.
    c:=&http.Client{Transport:rewriteTransport{s.URL}}
    if _,err:=inventory(context.Background(),c);err!=nil{t.Fatal(err)}
}
type rewriteTransport struct{ base string }
func (t rewriteTransport) RoundTrip(r *http.Request)(*http.Response,error){
    req,err:=http.NewRequestWithContext(r.Context(),r.Method,t.base+r.URL.RequestURI(),nil)
    if err!=nil{return nil,err}
    return http.DefaultTransport.RoundTrip(req)
}


func TestRootOnlyPower(t *testing.T) {
    calls := 0
    fail := true
    p := &powerController{run:func(_ context.Context, action string) error {
        calls++
        if action != "poweroff" && action != "reboot" { t.Fatal("Invalid action executed") }
        if fail { return errors.New("simulated failure") }
        return nil
    }}
    h := handler(nil,nil,p)
    request := func(method,path,body string, peer *peerConn, status int) {
        r := httptest.NewRequest(method,path,strings.NewReader(body))
        r.Header.Set("X-UID","0")
        if peer != nil { r = r.WithContext(connectionContext(r.Context(),peer)) }
        w := httptest.NewRecorder()
        h.ServeHTTP(w,r)
        if w.Code != status { t.Fatalf("%s %s: got %d, want %d",method,path,w.Code,status) }
    }
    c1,c2 := net.Pipe()
    defer c1.Close()
    defer c2.Close()
    root := &peerConn{Conn:c1,uid:0}
    api := &peerConn{Conn:c1,uid:1234}
    request("GET","/internal/power/health","",nil,403)
    request("POST","/internal/power","reboot",api,403)
    request("POST","/internal/power","poweroff",nil,403)
    request("GET","/internal/power/health","",root,200)
    request("POST","/internal/power","reboot;sh",root,400)
    request("POST","/internal/power","anything",root,400)
    if calls != 0 { t.Fatal("Health or unauthorized action executed") }
    request("POST","/internal/power","reboot",root,500)
    fail = false
    request("POST","/internal/power","poweroff",root,202)
    request("POST","/internal/power","reboot",root,409)
    if calls != 2 { t.Fatalf("Unexpected runner calls: %d",calls) }
}
