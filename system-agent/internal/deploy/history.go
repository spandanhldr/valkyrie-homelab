// Package deploy reports the homepage release history from the launcher log and the
// two release archives kept on the boot USB. Read-only; bounded reads only.
package deploy

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Paths struct {
	Log, Store, Release string
}

var Default = Paths{Log: "/var/log/valkyrie-home.log", Store: "/media/usb/valkyrie-home", Release: "/run/valkyrie-home/app/release.json"}

type Record struct {
	ID     string  `json:"id"`
	Status string  `json:"status"`
	Saved  bool    `json:"saved"`
	Time   *string `json:"time"`
	Actor  *string `json:"actor"`
	Source *string `json:"source"`
}

type History struct {
	Active   *string  `json:"active"`
	Records  []Record `json:"records"`
	Warnings []string `json:"warnings"`
}

var (
	shaRE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	actorRE = regexp.MustCompile(`^[\w.\[\]-]{1,80}$`)
	eventRE = regexp.MustCompile(`^(Healthy homepage|Saved on USB|Rejecting release) ([0-9a-f]{40})(?: .*|)$`)
)

type meta struct{ Source, Actor string }

func parseMeta(b []byte) (meta, bool) {
	var m struct {
		Source string `json:"source"`
		Actor  string `json:"actor"`
	}
	if json.Unmarshal(b, &m) != nil || !shaRE.MatchString(m.Source) || !actorRE.MatchString(m.Actor) {
		return meta{}, false
	}
	return meta{m.Source, m.Actor}, true
}

func readArchive(path string) (string, *meta, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return "", nil, err
	}
	defer z.Close()
	sha := z.Comment
	if !shaRE.MatchString(sha) {
		return "", nil, errors.New("unknown archive")
	}
	for _, f := range z.File {
		if f.Name == "release.json" && f.UncompressedSize64 < 1024 {
			r, err := f.Open()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(io.LimitReader(r, 1024))
			r.Close()
			if m, ok := parseMeta(b); ok {
				return sha, &m, nil
			}
		}
	}
	return sha, nil, nil
}

func str(s string) *string { return &s }

func (p Paths) Read() History {
	order := []string{}
	rows := map[string]*Record{}
	row := func(sha string) *Record {
		if r, ok := rows[sha]; ok {
			return r
		}
		r := &Record{ID: sha, Status: "healthy"}
		rows[sha] = r
		order = append(order, sha)
		return r
	}
	touch := func(sha string) { // move to the end: most recent event last
		for i, s := range order {
			if s == sha {
				order = append(append(order[:i:i], order[i+1:]...), sha)
				return
			}
		}
	}
	var active string
	warnings := []string{}
	for _, name := range []string{"previous", "current"} {
		path := filepath.Join(p.Store, name+".zip")
		sha, m, err := readArchive(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			warnings = append(warnings, "Cannot read the "+name+" USB archive.")
			continue
		}
		r := row(sha)
		r.Saved, r.Status = true, "saved"
		if m != nil {
			r.Source, r.Actor = str(m.Source), str(m.Actor)
		}
		if name == "current" {
			if st, err := os.Stat(path); err == nil {
				r.Time = str(st.ModTime().UTC().Format(time.RFC3339))
			}
			if b, err := os.ReadFile(p.Release); err == nil && m != nil {
				if cur, ok := parseMeta(b); ok && cur == *m {
					active = sha
				}
			}
		}
	}
	if f, err := os.Open(p.Log); err == nil {
		const tail = 131072
		if st, err := f.Stat(); err == nil && st.Size() > tail {
			f.Seek(st.Size()-tail, io.SeekStart)
		}
		data, _ := io.ReadAll(io.LimitReader(f, tail))
		f.Close()
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			m := eventRE.FindStringSubmatch(strings.TrimRight(sc.Text(), "\r"))
			if m == nil {
				continue
			}
			r := row(m[2])
			switch m[1] {
			case "Healthy homepage":
				active, r.Status = m[2], "healthy"
			case "Saved on USB":
				r.Saved, r.Status = true, "saved"
			default:
				r.Status = "rejected"
				if active == m[2] {
					active = ""
				}
			}
			touch(m[2])
		}
	} else {
		warnings = append(warnings, "Launcher log unavailable. Showing USB records only.")
	}
	h := History{Records: []Record{}, Warnings: warnings}
	if active != "" {
		rows[active].Status = "active"
		h.Active = str(active)
	}
	for i := len(order) - 1; i >= 0 && len(h.Records) < 100; i-- {
		h.Records = append(h.Records, *rows[order[i]])
	}
	return h
}
