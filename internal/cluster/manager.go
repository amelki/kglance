package cluster

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"vuek8/internal/config"
	"vuek8/internal/kube"

	"k8s.io/client-go/util/homedir"
)

type ClusterInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	ContextName string `json:"contextName"`
	Server      string `json:"server"`
	FilePath    string `json:"filePath"`
	Hidden      bool   `json:"hidden"`
	Active      bool   `json:"active"`
	IsDefault   bool   `json:"isDefault"`
	Error       string `json:"error,omitempty"`
	Icon        string `json:"icon,omitempty"`
	Origin      string `json:"origin,omitempty"` // kube | managed | imported | env
}

// SourceInfo describes one scanned kubeconfig location, for the sources UI.
type SourceInfo struct {
	Path      string `json:"path"`
	Label     string `json:"label"`
	Kind      string `json:"kind"`     // file | dir
	Category  string `json:"category"` // builtin | managed | imported | env
	Removable bool   `json:"removable"`
	Exists    bool   `json:"exists"`
	Count     int    `json:"count"` // clusters discovered in this source
}

type Manager struct {
	mu           sync.RWMutex
	discovered   []DiscoveredCluster
	cfg          *config.Config
	extraSources []config.KubeconfigSource // implicit: --kubeconfig + $KUBECONFIG
	activeID     string
	activeCache  *kube.Cache
	cancelFn     context.CancelFunc
}

func NewManager(initialKubeconfig string) (*Manager, error) {
	cfg, _ := config.Load()

	mgr := &Manager{
		cfg:          cfg,
		extraSources: implicitSources(initialKubeconfig),
	}
	discovered := Discover(mgr.effectiveSources())
	mgr.discovered = discovered

	// Pick initial cluster
	initialID := ""
	if initialKubeconfig != "" {
		// Explicit --kubeconfig flag
		for _, d := range discovered {
			if d.KubeconfigPath == initialKubeconfig && d.IsDefault {
				initialID = d.ID
				break
			}
		}
		if initialID == "" {
			for _, d := range discovered {
				if d.KubeconfigPath == initialKubeconfig {
					initialID = d.ID
					break
				}
			}
		}
	} else if saved := cfg.GetSettings().ActiveCluster; saved != "" {
		// Restore last active cluster from settings
		for _, d := range discovered {
			if d.ID == saved {
				initialID = saved
				break
			}
		}
	}
	if initialID == "" && len(discovered) > 0 {
		// Pick first non-hidden default context
		for _, d := range discovered {
			if d.IsDefault && !cfg.GetPrefs(d.ID).Hidden {
				initialID = d.ID
				break
			}
		}
		if initialID == "" {
			initialID = discovered[0].ID
		}
	}

	if initialID != "" {
		if err := mgr.SwitchTo(initialID); err != nil {
			// Try to start anyway, just without a working cache
			fmt.Printf("Warning: failed to connect to initial cluster: %v\n", err)
		}
	}

	return mgr, nil
}

func (m *Manager) RefreshDiscovery() {
	m.mu.RLock()
	srcs := m.effectiveSources()
	m.mu.RUnlock()
	fresh := Discover(srcs)
	m.mu.Lock()
	m.discovered = fresh
	m.mu.Unlock()
}

// effectiveSources combines user-configured sources with the implicit ones
// derived from --kubeconfig and $KUBECONFIG. Callers should hold m.mu.
func (m *Manager) effectiveSources() []config.KubeconfigSource {
	srcs := make([]config.KubeconfigSource, 0, len(m.cfg.Sources)+len(m.extraSources))
	srcs = append(srcs, m.cfg.Sources...)
	srcs = append(srcs, m.extraSources...)
	return srcs
}

// implicitSources turns the --kubeconfig flag and the $KUBECONFIG environment
// variable into file sources, so configs living outside ~/.kube/ are discovered
// automatically without the user importing them by hand. These are never
// persisted to config.json.
func implicitSources(initialKubeconfig string) []config.KubeconfigSource {
	var srcs []config.KubeconfigSource
	seen := make(map[string]bool)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		p = expandHome(p)
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if seen[p] {
			return
		}
		seen[p] = true
		srcs = append(srcs, config.KubeconfigSource{Path: p, Kind: "file"})
	}

	add(initialKubeconfig)

	sep := ":"
	if runtime.GOOS == "windows" {
		sep = ";"
	}
	for _, p := range strings.Split(os.Getenv("KUBECONFIG"), sep) {
		add(p)
	}
	return srcs
}

func expandHome(p string) string {
	if p == "~" {
		return homedir.HomeDir()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homedir.HomeDir(), p[2:])
	}
	return p
}

// isUnder reports whether path sits directly or transitively inside dir.
func isUnder(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (m *Manager) ListClusters() []ClusterInfo {
	m.RefreshDiscovery()
	m.mu.RLock()
	defer m.mu.RUnlock()

	infos := make([]ClusterInfo, 0, len(m.discovered))
	for _, d := range m.discovered {
		prefs := m.cfg.GetPrefs(d.ID)
		displayName := prefs.DisplayName
		if displayName == "" {
			displayName = d.ContextName
		}
		errMsg := ""
		if d.ID == m.activeID && m.activeCache != nil {
			p := m.activeCache.GetProgress()
			errMsg = p.Error
		}
		infos = append(infos, ClusterInfo{
			ID:          d.ID,
			DisplayName: displayName,
			ContextName: d.ContextName,
			Server:      d.ClusterServer,
			FilePath:    d.KubeconfigPath,
			Hidden:      prefs.Hidden,
			Active:      d.ID == m.activeID,
			IsDefault:   d.IsDefault,
			Error:       errMsg,
			Icon:        prefs.Icon,
			Origin:      m.originFor(d.KubeconfigPath),
		})
	}
	return infos
}

// originFor classifies where a discovered kubeconfig came from. Caller holds m.mu.
func (m *Manager) originFor(path string) string {
	if isUnder(path, KubeDir()) {
		return "kube"
	}
	if isUnder(path, config.ManagedKubeconfigDir()) {
		return "managed"
	}
	for _, s := range m.cfg.Sources {
		if s.Kind == "dir" && isUnder(path, s.Path) {
			return "imported"
		}
		if s.Path == path {
			return "imported"
		}
	}
	return "env"
}

func (m *Manager) ActiveClusterInfo() (kubeconfigPath, contextName string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, d := range m.discovered {
		if d.ID == m.activeID {
			return d.KubeconfigPath, d.ContextName
		}
	}
	return "", ""
}

func (m *Manager) ActiveID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeID
}

func (m *Manager) GetCache() *kube.Cache {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeCache
}

func (m *Manager) SwitchTo(id string) error {
	// Find the cluster
	var target *DiscoveredCluster
	for _, d := range m.discovered {
		if d.ID == id {
			d := d
			target = &d
			break
		}
	}
	if target == nil {
		return fmt.Errorf("cluster not found: %s", id)
	}

	// Create new client
	client, err := kube.NewClientWithContext(target.KubeconfigPath, target.ContextName)
	if err != nil {
		return fmt.Errorf("failed to create client: %w", err)
	}

	m.mu.Lock()
	// Stop old cache
	if m.cancelFn != nil {
		m.cancelFn()
	}

	// Start new cache
	ctx, cancel := context.WithCancel(context.Background())
	cache := kube.NewCache(client, id)
	m.activeCache = cache
	m.activeID = id
	m.cancelFn = cancel
	// Save active cluster to settings
	s := m.cfg.GetSettings()
	s.ActiveCluster = id
	m.cfg.UpdateSettings(s)
	m.cfg.Save()
	m.mu.Unlock()

	cache.Start(ctx)
	return nil
}

func (m *Manager) Rename(id, displayName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.SetDisplayName(id, displayName)
	return m.cfg.Save()
}

func (m *Manager) SetIcon(id, icon string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.SetIcon(id, icon)
	return m.cfg.Save()
}

func (m *Manager) SetHidden(id string, hidden bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.SetHidden(id, hidden)
	return m.cfg.Save()
}

// AddSource registers an external kubeconfig file or directory and re-scans.
func (m *Manager) AddSource(path, kind string) error {
	m.mu.Lock()
	m.cfg.AddSource(path, kind)
	err := m.cfg.Save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.RefreshDiscovery()
	return nil
}

// RemoveSource stops scanning a source. For pasted configs (files vuek8 owns in
// its managed directory) the file is deleted; for imported references only the
// config entry is dropped, leaving the original file untouched.
func (m *Manager) RemoveSource(path string) error {
	if isUnder(path, config.ManagedKubeconfigDir()) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else {
		m.mu.Lock()
		m.cfg.RemoveSource(path)
		err := m.cfg.Save()
		m.mu.Unlock()
		if err != nil {
			return err
		}
	}
	m.RefreshDiscovery()
	return nil
}

// ListSources returns every scanned location with metadata for the sources UI.
func (m *Manager) ListSources() []SourceInfo {
	m.mu.RLock()
	persisted := append([]config.KubeconfigSource{}, m.cfg.Sources...)
	implicit := append([]config.KubeconfigSource{}, m.extraSources...)
	m.mu.RUnlock()

	var out []SourceInfo

	// Built-in ~/.kube/
	kubeDir := KubeDir()
	out = append(out, SourceInfo{
		Path:     kubeDir,
		Label:    "~/.kube/",
		Kind:     "dir",
		Category: "builtin",
		Exists:   dirExists(kubeDir),
		Count:    len(scanDir(kubeDir)),
	})

	// Managed pasted files (each individually removable).
	managedDir := config.ManagedKubeconfigDir()
	if entries, err := os.ReadDir(managedDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || strings.HasSuffix(e.Name(), ".old") {
				continue
			}
			p := filepath.Join(managedDir, e.Name())
			out = append(out, SourceInfo{
				Path:      p,
				Label:     e.Name(),
				Kind:      "file",
				Category:  "managed",
				Removable: true,
				Exists:    true,
				Count:     len(parseKubeconfig(p)),
			})
		}
	}

	// User-imported references.
	for _, s := range persisted {
		out = append(out, SourceInfo{
			Path:      s.Path,
			Label:     s.Path,
			Kind:      s.Kind,
			Category:  "imported",
			Removable: true,
			Exists:    pathExists(s.Path),
			Count:     countIn(s),
		})
	}

	// Implicit $KUBECONFIG / --kubeconfig entries (skip ones already covered).
	for _, s := range implicit {
		if isUnder(s.Path, kubeDir) || containsPath(persisted, s.Path) {
			continue
		}
		out = append(out, SourceInfo{
			Path:     s.Path,
			Label:    s.Path,
			Kind:     s.Kind,
			Category: "env",
			Exists:   pathExists(s.Path),
			Count:    countIn(s),
		})
	}

	return out
}

func countIn(s config.KubeconfigSource) int {
	if s.Kind == "dir" {
		return len(scanDir(s.Path))
	}
	return len(parseKubeconfig(s.Path))
}

func containsPath(srcs []config.KubeconfigSource, path string) bool {
	for _, s := range srcs {
		if s.Path == path {
			return true
		}
	}
	return false
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func (m *Manager) Config() *config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

func (m *Manager) GetSettings() config.Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.GetSettings()
}

func (m *Manager) UpdateSettings(s config.Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.UpdateSettings(s)
	return m.cfg.Save()
}
