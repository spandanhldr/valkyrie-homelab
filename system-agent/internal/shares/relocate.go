package shares

import (
	"context"

	"valkyrie.local/system-agent/internal/storage"
)

// Using lists the shares whose folder is on the disk mounted at root.
func (m *Manager) Using(root string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.load()
	if err != nil {
		return nil
	}
	out := []string{}
	for _, s := range list {
		if storage.Under(s.Path, root) {
			out = append(out, s.Name)
		}
	}
	return out
}

// StopService stops Samba so nothing writes to shared folders (a disk is being copied).
func (m *Manager) StopService(ctx context.Context) {
	m.Run(ctx, nil, "rc-service", "samba", "stop")
}

// StartService starts Samba again if any share is configured.
func (m *Manager) StartService(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.load()
	if err != nil || len(list) == 0 {
		return err
	}
	_, err = m.Run(ctx, nil, "rc-service", "samba", "start")
	return err
}

// Relocate points every share on root at the same folder under newRoot, writes the Samba
// configuration, starts Samba and saves the system configuration. It returns the shares
// changed.
func (m *Manager) Relocate(ctx context.Context, root, newRoot string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.load()
	if err != nil {
		return nil, err
	}
	var changed []string
	for i := range list {
		if p, n := storage.ReplaceRoot(list[i].Path, root, newRoot); n > 0 {
			list[i].Path = p
			changed = append(changed, list[i].Name)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	return changed, m.apply(ctx, list)
}
