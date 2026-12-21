package versions

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	ErrInvalidManifest  = errors.New("invalid versions manifest")
	ErrUnknownComponent = errors.New("unknown component")
	ErrInvalidOverride  = errors.New("invalid version override")

	ociTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	floatingTags  = map[string]struct{}{
		"latest":  {},
		"main":    {},
		"master":  {},
		"edge":    {},
		"nightly": {},
		"dev":     {},
	}
)

// Manifest holds the pinned cluster and component image versions for area21.
type Manifest struct {
	SchemaVersion int                  `yaml:"schemaVersion"`
	Cluster       Cluster              `yaml:"cluster"`
	Components    map[string]Component `yaml:"components"`
}

// Cluster describes the default local Kubernetes provider and runtime paths.
type Cluster struct {
	Provider         string `yaml:"provider"`
	K3sImage         string `yaml:"k3sImage"`
	ContainerdSocket string `yaml:"containerdSocket"`
}

// Component pins a single container image repository, tag, and optional digest.
type Component struct {
	Repository string `yaml:"repository"`
	Tag        string `yaml:"tag"`
	Digest     string `yaml:"digest,omitempty"`
	Milestone  string `yaml:"milestone,omitempty"`
}

// Image returns the pinned image reference for the component.
func (c Component) Image() string {
	ref := c.Repository + ":" + c.Tag
	if c.Digest != "" {
		return ref + "@" + c.Digest
	}
	return ref
}

// Load reads and validates a versions.yaml manifest from disk.
func Load(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(data)
}

// Parse unmarshals and validates raw YAML bytes into a Manifest.
func Parse(data []byte) (Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	if err := validate(m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// ParseOverride parses a "component=tag" override specification.
func ParseOverride(raw string) (string, string, error) {
	name, tag, ok := strings.Cut(raw, "=")
	name = strings.TrimSpace(name)
	tag = strings.TrimSpace(tag)
	if !ok || name == "" || tag == "" {
		return "", "", fmt.Errorf("%w: expected component=tag, got %q", ErrInvalidOverride, raw)
	}
	if err := validateTag(name, tag, ErrInvalidOverride); err != nil {
		return "", "", err
	}
	return name, tag, nil
}

// WithOverrides returns a copy of the manifest with the given component tags replaced.
func (m Manifest) WithOverrides(overrides map[string]string) (Manifest, error) {
	out := m
	out.Components = maps.Clone(m.Components)
	if out.Components == nil {
		out.Components = map[string]Component{}
	}
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		tag := strings.TrimSpace(overrides[name])
		comp, ok := out.Components[name]
		if !ok {
			return Manifest{}, fmt.Errorf("%w: %s", ErrUnknownComponent, name)
		}
		if err := validateTag(name, tag, ErrInvalidOverride); err != nil {
			return Manifest{}, err
		}
		comp.Tag = tag
		comp.Digest = ""
		out.Components[name] = comp
	}
	return out, nil
}

// SortedNames returns component names in deterministic lexical order.
func (m Manifest) SortedNames() []string {
	return slices.Sorted(maps.Keys(m.Components))
}

func validate(m Manifest) error {
	if m.SchemaVersion != 1 {
		return fmt.Errorf("%w: schemaVersion must be 1, got %d", ErrInvalidManifest, m.SchemaVersion)
	}
	if err := validateCluster(m.Cluster); err != nil {
		return err
	}
	if len(m.Components) == 0 {
		return fmt.Errorf("%w: at least one component is required", ErrInvalidManifest)
	}
	for _, name := range m.SortedNames() {
		c := m.Components[name]
		if strings.TrimSpace(c.Repository) == "" {
			return fmt.Errorf("%w: component %s missing repository", ErrInvalidManifest, name)
		}
		if err := validateTag(name, c.Tag, ErrInvalidManifest); err != nil {
			return err
		}
	}
	return nil
}

func validateCluster(c Cluster) error {
	img := strings.TrimSpace(c.K3sImage)
	if img == "" {
		return nil
	}
	ref, _, _ := strings.Cut(img, "@")
	idx := strings.LastIndex(ref, ":")
	if idx <= 0 || idx == len(ref)-1 {
		return fmt.Errorf("%w: cluster.k3sImage %q must include a pinned tag", ErrInvalidManifest, img)
	}
	return validateTag("cluster.k3sImage", ref[idx+1:], ErrInvalidManifest)
}

func validateTag(component, tag string, sentinel error) error {
	if strings.TrimSpace(tag) == "" {
		return fmt.Errorf("%w: component %s missing tag", sentinel, component)
	}
	if _, floating := floatingTags[strings.ToLower(tag)]; floating {
		return fmt.Errorf("%w: %s cannot use floating tag %q", sentinel, component, tag)
	}
	if !ociTagPattern.MatchString(tag) {
		return fmt.Errorf("%w: %s tag %q is not a valid OCI tag", sentinel, component, tag)
	}
	return nil
}
