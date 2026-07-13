package cluster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"vuek8/internal/config"

	"k8s.io/client-go/tools/clientcmd"
)

// HandlePasteCluster validates a pasted kubeconfig, writes it to vuek8's managed
// directory, and returns the refreshed cluster list.
func HandlePasteCluster(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, err := writeManagedKubeconfig(req.Name, req.Content); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mgr.RefreshDiscovery()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(mgr.ListClusters())
	}
}

// HandleImportCluster registers an external kubeconfig file or directory as a
// source (kept as a live reference, never copied).
func HandleImportCluster(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		path := strings.TrimSpace(req.Path)
		if path == "" {
			http.Error(w, "path is required", http.StatusBadRequest)
			return
		}
		path = expandHome(path)
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}

		info, err := os.Stat(path)
		if err != nil {
			http.Error(w, "path not found: "+path, http.StatusBadRequest)
			return
		}

		kind := req.Kind
		if info.IsDir() {
			kind = "dir"
			if len(scanDir(path)) == 0 {
				http.Error(w, "no kubeconfig with contexts found in this folder", http.StatusBadRequest)
				return
			}
		} else {
			kind = "file"
			cfg, err := clientcmd.LoadFromFile(path)
			if err != nil {
				http.Error(w, "not a valid kubeconfig: "+err.Error(), http.StatusBadRequest)
				return
			}
			if len(cfg.Contexts) == 0 {
				http.Error(w, "no contexts found in this kubeconfig", http.StatusBadRequest)
				return
			}
		}

		if err := mgr.AddSource(path, kind); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(mgr.ListClusters())
	}
}

// HandleListSources returns every scanned kubeconfig location.
func HandleListSources(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(mgr.ListSources())
	}
}

// HandleRemoveSource stops scanning a source (and deletes the file if it is a
// pasted, vuek8-managed kubeconfig).
func HandleRemoveSource(mgr *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := mgr.RemoveSource(req.Path); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(mgr.ListSources())
	}
}

// HandlePickPath opens the OS-native file/folder dialog and returns the path.
func HandlePickPath() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Mode string `json:"mode"` // "file" | "dir"
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		path, err := PickPath(req.Mode)
		resp := map[string]string{"path": path}
		if err != nil {
			resp["error"] = err.Error()
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}
}

// writeManagedKubeconfig validates YAML and writes it into the managed dir under
// a sanitized, collision-free filename. Returns the written path.
func writeManagedKubeconfig(name, content string) (string, error) {
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("kubeconfig is empty")
	}
	cfg, err := clientcmd.Load([]byte(content))
	if err != nil {
		return "", fmt.Errorf("invalid kubeconfig: %w", err)
	}
	if len(cfg.Contexts) == 0 {
		return "", fmt.Errorf("no contexts found in this kubeconfig")
	}

	dir := config.ManagedKubeconfigDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}

	base := sanitizeFileName(name)
	if base == "" {
		base = "cluster"
	}
	path := uniquePath(dir, base)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return "", err
	}
	return path, nil
}

func sanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimSuffix(name, ".yaml")
	name = strings.TrimSuffix(name, ".yml")
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}

func uniquePath(dir, base string) string {
	path := filepath.Join(dir, base+".yaml")
	if !pathExists(path) {
		return path
	}
	for i := 2; ; i++ {
		path = filepath.Join(dir, fmt.Sprintf("%s-%d.yaml", base, i))
		if !pathExists(path) {
			return path
		}
	}
}
