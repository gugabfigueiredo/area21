package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gugabfigueiredo/area21/versions"
	"gopkg.in/yaml.v3"
)

const (
	imagePrefix      = "image:"
	buildPrefix      = "build:"
	outsideImageRepo = "a21-part/"
	outsideTagLength = 16
	importAttempts   = 3
	referenceForms   = "image:<image>, build:<folder> or a part file such as ./my-relay.yaml"
)

// ErrInvalidPart reports a part of the user's own that is described wrongly.
var ErrInvalidPart = errors.New("invalid part")

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// OutsidePart describes a part that area21 does not ship; a part file holds the same fields.
type OutsidePart struct {
	Name    string            `yaml:"name"`
	Role    Role              `yaml:"role"`
	Image   string            `yaml:"image"`
	Build   string            `yaml:"build"`
	Port    int               `yaml:"port"`
	Health  string            `yaml:"health"`
	Metrics string            `yaml:"metrics"`
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
	Data    string            `yaml:"data"`
}

// Source says where the part comes from, in the form --relay takes.
func (o OutsidePart) Source() string {
	if o.Build != "" {
		return buildPrefix + o.Build
	}
	return imagePrefix + o.Image
}

func isOutsideReference(raw string) bool {
	return strings.HasPrefix(raw, imagePrefix) || strings.HasPrefix(raw, buildPrefix) ||
		strings.HasSuffix(raw, ".yaml") || strings.HasSuffix(raw, ".yml")
}

func parseOutsidePart(raw string) (OutsidePart, error) {
	part := OutsidePart{Role: RoleRelay}
	var err error
	switch {
	case strings.HasPrefix(raw, imagePrefix):
		part.Image = strings.TrimPrefix(raw, imagePrefix)
		part.Name = defaultPartName(imageBaseName(part.Image))
	case strings.HasPrefix(raw, buildPrefix):
		if part.Build = strings.TrimPrefix(raw, buildPrefix); part.Build != "" {
			if part.Build, err = resolveFolder(part.Build, "."); err != nil {
				return OutsidePart{}, err
			}
			part.Name = defaultPartName(filepath.Base(part.Build))
		}
	default:
		if part, err = readPartFile(raw); err != nil {
			return OutsidePart{}, err
		}
	}
	if err := part.validate(); err != nil {
		return OutsidePart{}, fmt.Errorf("%w %s: %w", ErrInvalidPart, raw, err)
	}
	return part, nil
}

func readPartFile(path string) (OutsidePart, error) {
	expanded, err := expandHome(path)
	if err != nil {
		return OutsidePart{}, err
	}
	raw, err := os.ReadFile(expanded)
	if err != nil {
		return OutsidePart{}, fmt.Errorf("read part file: %w", err)
	}
	var part OutsidePart
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&part); err != nil {
		return OutsidePart{}, fmt.Errorf("%w %s: %w", ErrInvalidPart, path, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return OutsidePart{}, fmt.Errorf("%w %s: a part file describes one part", ErrInvalidPart, path)
	}
	if part.Build != "" {
		if part.Build, err = resolveFolder(part.Build, filepath.Dir(expanded)); err != nil {
			return OutsidePart{}, err
		}
	}
	return part, nil
}

func resolveFolder(folder, base string) (string, error) {
	expanded, err := expandHome(folder)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(base, expanded)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve folder %s: %w", folder, err)
	}
	if info, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("%w: folder to build: %w", ErrInvalidPart, err)
	} else if !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a folder", ErrInvalidPart, abs)
	}
	return abs, nil
}

func (o OutsidePart) validate() error {
	switch {
	case o.Role != RoleRelay:
		return fmt.Errorf("role %q cannot be filled by your own part yet (valid: %s)", o.Role, RoleRelay)
	case (o.Image == "") == (o.Build == ""):
		return errors.New("give either an image or a folder to build")
	case strings.HasPrefix(o.Image, "-") || strings.ContainsAny(o.Image, " \t\n"):
		return fmt.Errorf("%q is not an image", o.Image)
	case !runIDPattern.MatchString(o.Name):
		return fmt.Errorf("name %q must be lowercase letters, digits and dashes, at most 40; set it in a part file", o.Name)
	case isReservedPartName(o.Name):
		return fmt.Errorf("name %q is taken by area21", o.Name)
	case o.Port < 0 || o.Port > 65535:
		return fmt.Errorf("port %d is out of range", o.Port)
	case o.Health != "" && !strings.HasPrefix(o.Health, "/"):
		return fmt.Errorf("health %q must be a path that starts with /", o.Health)
	case o.Metrics != "" && !strings.HasPrefix(o.Metrics, "/"):
		return fmt.Errorf("metrics %q must be a path that starts with /", o.Metrics)
	case o.Data != "" && (!strings.HasPrefix(o.Data, "/") || filepath.Clean(o.Data) == "/"):
		return fmt.Errorf("data %q must be a folder inside the container, such as /data", o.Data)
	}
	for _, name := range slices.Sorted(maps.Keys(o.Env)) {
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("env name %q is not valid", name)
		}
	}
	return nil
}

// WHY: the name is also the scorecard target, and results of a user's part must never land on "baseline".
func isReservedPartName(name string) bool {
	return name == "baseline" || slices.ContainsFunc(partSpecs(), func(p Part) bool { return p.Name == name })
}

func defaultPartName(raw string) string {
	name := strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(raw))
	if isReservedPartName(name) {
		return "my-" + name
	}
	return name
}

func imageBaseName(image string) string {
	image, _, _ = strings.Cut(image, "@")
	name := image[strings.LastIndex(image, "/")+1:]
	name, _, _ = strings.Cut(name, ":")
	return name
}

type dockerImage struct {
	ID     string `json:"Id"`
	Config struct {
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	} `json:"Config"`
}

func (m *Manager) prepareOutsideParts(ctx context.Context, kc string, opts UpOptions) (UpOptions, error) {
	if !slices.ContainsFunc(opts.Parts, func(p Part) bool { return p.Outside != nil }) {
		return opts, nil
	}
	cluster, err := localClusterName(kc, m.opts.Context)
	if err != nil {
		return UpOptions{}, err
	}
	opts.Parts = slices.Clone(opts.Parts)
	opts.Manifest.Components = maps.Clone(opts.Manifest.Components)
	for i, part := range opts.Parts {
		if part.Outside == nil {
			continue
		}
		if _, taken := opts.Manifest.Components[part.Name]; taken {
			return UpOptions{}, fmt.Errorf("%w: name %q is taken in versions.yaml; set another in a part file", ErrInvalidPart, part.Name)
		}
		outside, component, err := m.prepareOutsidePart(ctx, cluster, *part.Outside)
		if err != nil {
			return UpOptions{}, fmt.Errorf("prepare %s: %w", part.Name, err)
		}
		opts.Parts[i].Outside = &outside
		if opts.Manifest.Components == nil {
			opts.Manifest.Components = map[string]versions.Component{}
		}
		opts.Manifest.Components[part.Name] = component
	}
	return opts, nil
}

func (m *Manager) prepareOutsidePart(ctx context.Context, cluster string, part OutsidePart) (OutsidePart, versions.Component, error) {
	image, err := m.outsideImage(ctx, part)
	if err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	if part.Port == 0 {
		if part.Port, err = image.onlyPort(); err != nil {
			return OutsidePart{}, versions.Component{}, err
		}
	}
	_, digest, _ := strings.Cut(image.ID, ":")
	if len(digest) < outsideTagLength {
		return OutsidePart{}, versions.Component{}, fmt.Errorf("docker gave no usable id for %s: %q", part.Source(), image.ID)
	}
	// WHY: the tag names the exact content, so a node can never run an older build of the same name.
	component := versions.Component{Repository: outsideImageRepo + part.Name, Tag: digest[:outsideTagLength]}
	if _, err := m.runner.Run(ctx, "docker", "tag", image.ID, component.Image()); err != nil {
		return OutsidePart{}, versions.Component{}, fmt.Errorf("tag image: %w", err)
	}
	if err := m.importImage(ctx, cluster, component.Image()); err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	return part, component, nil
}

func (m *Manager) outsideImage(ctx context.Context, part OutsidePart) (dockerImage, error) {
	ref := part.Image
	if part.Build != "" {
		// WHY: attestations give every rebuild a new image id, and docker without buildx has no --provenance flag https://docs.docker.com/build/building/variables/#buildx_no_default_attestations
		out, err := m.runner.Run(ctx, "env", "BUILDX_NO_DEFAULT_ATTESTATIONS=1", "docker", "build", "--quiet", part.Build)
		if err != nil {
			return dockerImage{}, fmt.Errorf("build image: %w", err)
		}
		ref = strings.TrimSpace(string(out))
	} else if _, err := m.runner.Run(ctx, "docker", "image", "inspect", ref); err != nil {
		if _, err := m.runner.Run(ctx, "docker", "pull", "--quiet", ref); err != nil {
			return dockerImage{}, fmt.Errorf("image is not on this machine and cannot be pulled: %w", err)
		}
	}
	out, err := m.runner.Run(ctx, "docker", "image", "inspect", ref)
	if err != nil {
		return dockerImage{}, fmt.Errorf("inspect image: %w", err)
	}
	var images []dockerImage
	if err := json.Unmarshal(out, &images); err != nil {
		return dockerImage{}, fmt.Errorf("decode image %s: %w", ref, err)
	}
	if len(images) != 1 {
		return dockerImage{}, fmt.Errorf("docker knows %d images as %s", len(images), ref)
	}
	return images[0], nil
}

func (i dockerImage) onlyPort() (int, error) {
	var ports []string
	for _, exposed := range slices.Sorted(maps.Keys(i.Config.ExposedPorts)) {
		if port, ok := strings.CutSuffix(exposed, "/tcp"); ok {
			ports = append(ports, port)
		}
	}
	if len(ports) != 1 {
		return 0, fmt.Errorf("%w: the image exposes %d ports, so set port in a part file", ErrInvalidPart, len(ports))
	}
	port, err := strconv.Atoi(ports[0])
	if err != nil {
		return 0, fmt.Errorf("%w: the image exposes port %q, so set port in a part file", ErrInvalidPart, ports[0])
	}
	return port, nil
}

func (m *Manager) importImage(ctx context.Context, cluster, image string) error {
	nodes, err := m.clusterNodes(ctx, cluster)
	if err != nil {
		return err
	}
	lacking, err := m.nodesLacking(ctx, nodes, image)
	if err != nil || len(lacking) == 0 {
		return err
	}

	// WHY: two k3d imports at once fail, or both report success and leave a node without the image, so they take turns and every node is asked.
	unlock, err := lockImports(ctx, cluster)
	if err != nil {
		return err
	}
	defer unlock()
	for range importAttempts {
		if _, err := m.runner.Run(ctx, "k3d", "image", "import", image, "-c", cluster); err != nil {
			return fmt.Errorf("%w: import %s: %w", ErrLabFault, image, err)
		}
		if lacking, err = m.nodesLacking(ctx, nodes, image); err != nil || len(lacking) == 0 {
			return err
		}
	}
	return fmt.Errorf("%w: %s was imported %d times but is not on %s", ErrLabFault, image, importAttempts, strings.Join(lacking, ", "))
}

func (m *Manager) clusterNodes(ctx context.Context, cluster string) ([]string, error) {
	out, err := m.runner.Run(ctx, "k3d", "node", "list", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("list nodes of %s: %w", cluster, err)
	}
	var all []struct {
		Name   string            `json:"name"`
		Role   string            `json:"role"`
		Labels map[string]string `json:"runtimeLabels"`
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, fmt.Errorf("decode nodes of %s: %w", cluster, err)
	}
	var nodes []string
	for _, node := range all {
		if node.Labels["k3d.cluster"] == cluster && (node.Role == "server" || node.Role == "agent") {
			nodes = append(nodes, node.Name)
		}
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("k3d cluster %s has no nodes on this machine", cluster)
	}
	return nodes, nil
}

func (m *Manager) nodesLacking(ctx context.Context, nodes []string, image string) ([]string, error) {
	ref := "docker.io/" + image
	var lacking []string
	for _, node := range nodes {
		out, err := m.runner.Run(ctx, "docker", "exec", node, "ctr", "-n", "k8s.io", "images", "ls", "-q", "name=="+ref)
		if err != nil {
			return nil, fmt.Errorf("list images of node %s: %w", node, err)
		}
		if strings.TrimSpace(string(out)) != ref {
			lacking = append(lacking, node)
		}
	}
	return lacking, nil
}

func (o OutsidePart) readiness() string {
	if o.Health == "" {
		return fmt.Sprintf("port %d", o.Port)
	}
	return fmt.Sprintf("port %d at %s", o.Port, o.Health)
}

func (o OutsidePart) chartValues() ([]byte, error) {
	return json.Marshal(map[string]any{
		"name": o.Name, "port": o.Port, "health": o.Health, "metrics": o.Metrics, "args": o.Args, "env": o.Env, "data": o.Data,
	})
}
