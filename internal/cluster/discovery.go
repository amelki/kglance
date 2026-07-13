package cluster

import (
	"os"
	"path/filepath"
	"strings"

	"vuek8/internal/config"

	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/homedir"
)

type DiscoveredCluster struct {
	ID             string // kubeconfigPath#contextName
	KubeconfigPath string
	ContextName    string
	ClusterServer  string
	IsDefault      bool // true if this is the file's current-context
}

// KubeDir is the built-in directory scanned for kubeconfigs (~/.kube).
func KubeDir() string {
	return filepath.Join(homedir.HomeDir(), ".kube")
}

// Discover returns every cluster context found across all sources: the built-in
// ~/.kube/ directory, vuek8's managed paste directory, and any extra sources
// the user has configured. Contexts are de-duplicated by ID (path#context), so
// a source that overlaps ~/.kube/ never produces duplicates.
func Discover(sources []config.KubeconfigSource) []DiscoveredCluster {
	seen := make(map[string]bool)
	var results []DiscoveredCluster

	add := func(clusters []DiscoveredCluster) {
		for _, c := range clusters {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			results = append(results, c)
		}
	}

	add(scanDir(KubeDir()))
	add(scanDir(config.ManagedKubeconfigDir()))
	for _, s := range sources {
		if s.Kind == "dir" {
			add(scanDir(s.Path))
		} else {
			add(parseKubeconfig(s.Path))
		}
	}
	return results
}

func scanDir(dir string) []DiscoveredCluster {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var results []DiscoveredCluster
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".old") {
			continue
		}

		path := filepath.Join(dir, name)
		results = append(results, parseKubeconfig(path)...)
	}
	return results
}

func parseKubeconfig(path string) []DiscoveredCluster {
	config, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return nil
	}

	var results []DiscoveredCluster
	for ctxName, ctx := range config.Contexts {
		server := ""
		if cl, ok := config.Clusters[ctx.Cluster]; ok {
			server = cl.Server
		}
		results = append(results, DiscoveredCluster{
			ID:             path + "#" + ctxName,
			KubeconfigPath: path,
			ContextName:    ctxName,
			ClusterServer:  server,
			IsDefault:      ctxName == config.CurrentContext,
		})
	}
	return results
}
