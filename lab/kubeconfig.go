package lab

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

const KubeconfigEnv = "A21_KUBECONFIG"

var (
	ErrKubeconfigRequired         = errors.New("isolated kubeconfig path is required")
	ErrDefaultKubeconfigForbidden = errors.New("refusing to use default ~/.kube/config")
	ErrKubeconfigListForbidden    = errors.New("kubeconfig must be a single file path, not a list")
	ErrKubeconfigIsDir            = errors.New("kubeconfig path must be a file, not a directory")
	ErrInvalidClusterName         = errors.New("invalid cluster name")

	clusterNamePattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,30}[a-zA-Z0-9])?$`)
)

// ValidateClusterName enforces k3d's RFC-1123 cluster naming rules and rejects flag-like values.
func ValidateClusterName(name string) error {
	if !clusterNamePattern.MatchString(name) {
		return fmt.Errorf("%w: %q must match RFC-1123 (alphanumeric and hyphens, max 32 chars)", ErrInvalidClusterName, name)
	}
	return nil
}

// DefaultKubeconfig returns $A21_KUBECONFIG or ${XDG_CONFIG_HOME:-~/.config}/area21/kubeconfig.yaml.
func DefaultKubeconfig() (string, error) {
	if raw := strings.TrimSpace(os.Getenv(KubeconfigEnv)); raw != "" {
		return ValidateKubeconfig(raw)
	}
	cfgDir := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if cfgDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		cfgDir = filepath.Join(home, ".config")
	}
	return ValidateKubeconfig(filepath.Join(cfgDir, "area21", "kubeconfig.yaml"))
}

// ValidateKubeconfig ensures path is a single non-directory file and never resolves to ~/.kube/config.
func ValidateKubeconfig(path string) (string, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return "", ErrKubeconfigRequired
	}
	if strings.ContainsRune(p, filepath.ListSeparator) {
		return "", fmt.Errorf("%w: %q", ErrKubeconfigListForbidden, p)
	}
	expanded, err := expandHome(p)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve kubeconfig %q: %w", p, err)
	}
	resolved := evalRealPath(abs)

	if fi, err := os.Stat(resolved); err == nil && fi.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrKubeconfigIsDir, abs)
	}
	if home, err := os.UserHomeDir(); err == nil {
		defaultKC := evalRealPath(filepath.Join(home, ".kube", "config"))
		if samePath(resolved, defaultKC) {
			return "", fmt.Errorf("%w: set %s or pass --kubeconfig to an isolated file", ErrDefaultKubeconfigForbidden, KubeconfigEnv)
		}
	}
	return abs, nil
}

// KubeconfigOwnedByCluster reports whether path exists and declares only the exact k3d-<clusterName> cluster.
func KubeconfigOwnedByCluster(path, clusterName string) (bool, error) {
	if err := ValidateClusterName(clusterName); err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read kubeconfig %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return false, nil
	}

	var cfg kubeconfigDoc
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return false, nil
	}
	want := "k3d-" + clusterName
	if len(cfg.Clusters) == 0 || len(cfg.Contexts) == 0 {
		return false, nil
	}
	for _, c := range cfg.Clusters {
		if c.Name != want {
			return false, nil
		}
	}
	for _, ctx := range cfg.Contexts {
		if ctx.Name != want || ctx.Context.Cluster != want {
			return false, nil
		}
	}
	if cfg.CurrentContext != "" && cfg.CurrentContext != want {
		return false, nil
	}
	return true, nil
}

func localClusterName(path, context string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read kubeconfig: %w", err)
	}
	var cfg kubeconfigDoc
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return "", fmt.Errorf("decode kubeconfig %s: %w", path, err)
	}
	if context == "" {
		context = cfg.CurrentContext
	}
	name, isK3d := strings.CutPrefix(context, "k3d-")
	if !isK3d || ValidateClusterName(name) != nil {
		return "", fmt.Errorf("a part of your own needs a local k3d cluster, and context %q is not one", context)
	}
	return name, nil
}

type kubeconfigDoc struct {
	CurrentContext string `yaml:"current-context"`
	Clusters       []struct {
		Name string `yaml:"name"`
	} `yaml:"clusters"`
	Contexts []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster string `yaml:"cluster"`
		} `yaml:"context"`
	} `yaml:"contexts"`
}

func samePath(a, b string) bool {
	if runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	if p == "~" {
		return home, nil
	}
	return filepath.Join(home, p[2:]), nil
}

func evalRealPath(abs string) string {
	return evalRealPathDepth(abs, 0)
}

func evalRealPathDepth(abs string, depth int) string {
	if depth > 16 {
		return abs
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	// WHY: dangling symlinks fail EvalSymlinks; follow Readlink so links to absent ~/.kube/config are caught.
	if target, err := os.Readlink(abs); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(abs), target)
		}
		return evalRealPathDepth(filepath.Clean(target), depth+1)
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if target, err := os.Readlink(cur); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(cur), target)
			}
			parts := append([]string{filepath.Clean(target)}, tail...)
			return evalRealPathDepth(filepath.Join(parts...), depth+1)
		}
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Join(parts...)
		}
	}
}
