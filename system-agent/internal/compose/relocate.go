package compose

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"valkyrie.local/system-agent/internal/storage"
)

// Files of a saved project that may name host paths, rewritten when a disk moves.
var pathFiles = []string{"compose.yaml", ".env"}

// References reports whether a project's files name a path on root.
func References(folder, root string) bool {
	for _, f := range pathFiles {
		data, err := readRegular(filepath.Join(folder, f))
		if err == nil {
			if _, n := storage.ReplaceRoot(string(data), root, root+"\x00"); n > 0 {
				return true
			}
		}
	}
	return false
}

// Rewrite changes every path on root in a project's files to newRoot. The original of each
// changed file is kept next to it as <file>.before-migration. It returns the files changed.
func Rewrite(folder, root, newRoot string) ([]string, error) {
	var changed []string
	for _, f := range pathFiles {
		p := filepath.Join(folder, f)
		data, err := readRegular(p)
		if err != nil {
			continue
		}
		out, n := storage.ReplaceRoot(string(data), root, newRoot)
		if n == 0 {
			continue
		}
		st, _ := os.Lstat(p)
		if err := writeFile(p+".before-migration", data, st.Mode().Perm()); err != nil {
			return changed, err
		}
		if err := writeFile(p, []byte(out), st.Mode().Perm()); err != nil {
			return changed, err
		}
		changed = append(changed, p)
	}
	return changed, nil
}

// Unrewrite puts back the files Rewrite changed.
func Unrewrite(files []string) {
	for _, p := range files {
		if data, err := readRegular(p + ".before-migration"); err == nil {
			st, _ := os.Lstat(p)
			mode := os.FileMode(0o600)
			if st != nil {
				mode = st.Mode().Perm()
			}
			writeFile(p, data, mode)
			os.Remove(p + ".before-migration")
		}
	}
}

func readRegular(p string) ([]byte, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return nil, os.ErrInvalid
	}
	return os.ReadFile(p)
}

func writeFile(p string, data []byte, mode os.FileMode) error {
	tmp := p + ".tmp-migration"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

// Container is one Docker container and the host folders it uses.
type Container struct {
	Name    string   `json:"name"`
	Running bool     `json:"running"`
	Project string   `json:"project"` // Compose project, "" for docker run
	Folder  string   `json:"folder"`  // Compose project folder
	Mounts  []string `json:"mounts"`  // host paths (bind mounts and volume folders)
}

// Containers lists every container with its Compose project and mounted host paths.
func (m *Manager) Containers() ([]Container, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := m.Command(ctx, "/", "ps", "-aq")
	var ids bytes.Buffer
	cmd.Stdout = &ids
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	list := strings.Fields(ids.String())
	if len(list) == 0 {
		return []Container{}, nil
	}
	format := `{{.Name}}` + "\t" + `{{.State.Running}}` + "\t" + `{{index .Config.Labels "com.docker.compose.project"}}` + "\t" +
		`{{index .Config.Labels "com.docker.compose.project.working_dir"}}` + "\t" + `{{range .Mounts}}{{.Source}}` + "\x1f" + `{{end}}`
	cmd = m.Command(ctx, "/", append([]string{"inspect", "--format", format}, list...)...)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	res := []Container{}
	for _, line := range strings.Split(out.String(), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 5 {
			continue
		}
		c := Container{Name: strings.TrimPrefix(f[0], "/"), Running: f[1] == "true", Project: f[2], Folder: f[3], Mounts: []string{}}
		for _, s := range strings.Split(f[4], "\x1f") {
			if s != "" {
				c.Mounts = append(c.Mounts, s)
			}
		}
		res = append(res, c)
	}
	return res, nil
}

// Down removes a saved project's containers (named volumes are kept); Up starts them
// again from the project folder. Both return Compose's output.
func (m *Manager) Down(folder, project string) (string, error) {
	return m.compose(folder, project, "down", "--remove-orphans")
}

func (m *Manager) Up(folder, project string) (string, error) {
	return m.compose(folder, project, "up", "-d", "--wait", "--wait-timeout", "120")
}

func (m *Manager) compose(folder, project string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := m.Command(ctx, folder, append([]string{"compose", "--ansi", "never", "--progress", "plain", "-p", project, "-f", "compose.yaml"}, args...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// StopContainer stops one container (used for containers started outside Valkyrie).
func (m *Manager) StopContainer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return m.Command(ctx, "/", "stop", "--", name).Run()
}
