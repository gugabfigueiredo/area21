package lab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gugabfigueiredo/area21/internal/bridge"
	"github.com/gugabfigueiredo/area21/internal/hostile"
	"github.com/gugabfigueiredo/area21/versions"
	"gopkg.in/yaml.v3"
)

const (
	imagePrefix      = "image:"
	buildPrefix      = "build:"
	localPrefix      = "local:"
	outsideImageRepo = "a21-part/"
	bridgeImageRepo  = "area21/bridge"
	outsideTagLength = 16
	importAttempts   = 3
	referenceForms   = "image:<image>, build:<folder>, local:<port> or a part file such as ./my-relay.yaml"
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
	Local   string            `yaml:"local"`
	Port    int               `yaml:"port"`
	Health  string            `yaml:"health"`
	Metrics string            `yaml:"metrics"`
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
	Data    string            `yaml:"data"`

	bridge  versions.Component
	owner   string
	hostile bool
}

// Source says where the part comes from, in the form --relay takes.
func (o OutsidePart) Source() string {
	if o.Local != "" {
		return localPrefix + o.Local
	}
	if o.Build != "" {
		return buildPrefix + o.Build
	}
	return imagePrefix + o.Image
}

func isOutsideReference(raw string) bool {
	return strings.HasPrefix(raw, imagePrefix) || strings.HasPrefix(raw, buildPrefix) || strings.HasPrefix(raw, localPrefix) ||
		strings.HasSuffix(raw, ".yaml") || strings.HasSuffix(raw, ".yml")
}

func parseOutsidePart(raw string) (OutsidePart, error) {
	part := OutsidePart{Role: RoleRelay}
	var err error
	switch {
	case strings.HasPrefix(raw, imagePrefix):
		part.Image = strings.TrimPrefix(raw, imagePrefix)
	case strings.HasPrefix(raw, buildPrefix):
		if part.Build = strings.TrimPrefix(raw, buildPrefix); part.Build != "" {
			if part.Build, err = resolveFolder(part.Build, "."); err != nil {
				return OutsidePart{}, err
			}
		}
	case strings.HasPrefix(raw, localPrefix):
		part.Local = strings.TrimPrefix(raw, localPrefix)
	default:
		if part, err = readPartFile(raw); err != nil {
			return OutsidePart{}, err
		}
		if part, err = part.checked(); err != nil {
			return OutsidePart{}, fmt.Errorf("%w %s: %w", ErrInvalidPart, raw, err)
		}
		return part, nil
	}
	part.Name = part.defaultName()
	if part, err = part.checked(); err != nil {
		return OutsidePart{}, fmt.Errorf("%w %s: %w", ErrInvalidPart, raw, err)
	}
	return part, nil
}

// describedPart reads the fields of a part file from inside another file. Slot stands in for a role that is left out.
func describedPart(slot Role, node *yaml.Node) (OutsidePart, error) {
	var valid []string
	for _, field := range reflect.VisibleFields(reflect.TypeFor[OutsidePart]()) {
		if key := field.Tag.Get("yaml"); key != "" {
			valid = append(valid, key)
		}
	}
	for i := 0; i < len(node.Content); i += 2 {
		if key := node.Content[i]; !slices.Contains(valid, key.Value) {
			return OutsidePart{}, fmt.Errorf("line %d: there is no field %q (valid: %s)", key.Line, key.Value, strings.Join(valid, ", "))
		}
	}
	part := OutsidePart{Role: slot}
	err := node.Decode(&part)
	part.Role = cmp.Or(part.Role, slot)
	if err == nil && part.Role != slot {
		err = fmt.Errorf("its role is %s", part.Role)
	}
	if err == nil && part.Build != "" {
		part.Build, err = resolveFolder(part.Build, ".")
	}
	if err != nil {
		return OutsidePart{}, err
	}
	part.Name = cmp.Or(part.Name, part.defaultName())
	return part.checked()
}

func (o OutsidePart) defaultName() string {
	switch {
	case o.Image != "":
		return defaultPartName(imageBaseName(o.Image))
	case o.Build != "":
		return defaultPartName(filepath.Base(o.Build))
	case o.Local != "":
		return "local-relay"
	}
	return ""
}

func (o OutsidePart) checked() (OutsidePart, error) {
	if o.Local != "" {
		var err error
		if o.Local, err = localAddress(o.Local); err != nil {
			return OutsidePart{}, err
		}
	}
	if err := o.validate(); err != nil {
		return OutsidePart{}, err
	}
	return o, nil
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
	var port struct{ Port yaml.Node }
	if err := yaml.Unmarshal(raw, &port); err != nil {
		return OutsidePart{}, fmt.Errorf("%w %s: %w", ErrInvalidPart, path, err)
	}
	if err := checkNumbers(&port.Port); err != nil {
		return OutsidePart{}, fmt.Errorf("%w %s: %w", ErrInvalidPart, path, err)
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

func localAddress(raw string) (string, error) {
	host, port := "", raw
	if strings.Contains(raw, ":") {
		var err error
		if host, port, err = net.SplitHostPort(raw); err != nil {
			return "", fmt.Errorf("local %q is not a port or host:port", raw)
		}
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return "", fmt.Errorf("local %q is not a port or host:port", raw)
	}
	return net.JoinHostPort(cmp.Or(host, "127.0.0.1"), port), nil
}

func (o OutsidePart) sources() int {
	var n int
	for _, source := range []string{o.Image, o.Build, o.Local} {
		if source != "" {
			n++
		}
	}
	return n
}

func (o OutsidePart) validate() error {
	switch {
	case o.Role != RoleRelay:
		return fmt.Errorf("role %q cannot be filled by your own part yet (valid: %s)", o.Role, RoleRelay)
	case o.sources() != 1:
		return errors.New("give one of image, build (a folder) or local (a port on this machine)")
	case o.Local != "" && (o.Port != 0 || len(o.Args) > 0 || len(o.Env) > 0 || o.Data != ""):
		return errors.New("a program on this machine is already running, so port, args, env and data cannot be set for it")
	case strings.HasPrefix(o.Image, "-") || strings.ContainsAny(o.Image, " \t\n"):
		return fmt.Errorf("%q is not an image", o.Image)
	case !addressPattern.MatchString(o.Name):
		return fmt.Errorf("name %q must start with a letter and have only lowercase letters, digits and dashes, at most 40 in all; set it in a part file or description", o.Name)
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
	return name == "baseline" || name == labDNS || name == clnAliceNode || name == clnBobNode || slices.ContainsFunc(knownSpecs(), func(p Part) bool { return p.Name == name })
}

func defaultPartName(raw string) string {
	name := strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(raw))
	if isReservedPartName(name) || name != "" && name[0] >= '0' && name[0] <= '9' {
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
		if _, taken := opts.Manifest.Components[part.component()]; taken {
			return UpOptions{}, fmt.Errorf("%w: name %q is taken in versions.yaml; set another in a part file or description", ErrInvalidPart, part.component())
		}
		outside, component, err := m.prepareOutsidePart(ctx, cluster, *part.Outside)
		if err != nil {
			return UpOptions{}, fmt.Errorf("prepare %s: %w", part.Name, err)
		}
		opts.Parts[i].Outside = &outside
		if opts.Manifest.Components == nil {
			opts.Manifest.Components = map[string]versions.Component{}
		}
		opts.Manifest.Components[part.component()] = component
	}
	return opts, nil
}

func (m *Manager) prepareOutsidePart(ctx context.Context, cluster string, part OutsidePart) (OutsidePart, versions.Component, error) {
	if part.Local != "" {
		return m.prepareLocalPart(ctx, cluster, part)
	}
	if part.hostile {
		image, err := m.ownImage(ctx, cluster, HostileRelay, hostileImageRepo, hostile.WriteSource)
		return part, image, err
	}
	image, err := m.outsideImage(ctx, part)
	if err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	if part.Port == 0 {
		if part.Port, err = image.onlyPort(); err != nil {
			return OutsidePart{}, versions.Component{}, err
		}
	}
	component, err := m.loadImage(ctx, cluster, outsideImageRepo+part.Name, image.ID)
	if err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	return part, component, nil
}

func (m *Manager) prepareLocalPart(ctx context.Context, cluster string, part OutsidePart) (OutsidePart, versions.Component, error) {
	if err := checkProgram(ctx, part); err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	image, err := m.ownImage(ctx, cluster, "bridge", bridgeImageRepo, bridge.WriteSource)
	if err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	part.bridge = image
	host, port, err := net.SplitHostPort(part.Local)
	if err != nil {
		return OutsidePart{}, versions.Component{}, err
	}
	secret, err := randomSecret()
	if err != nil {
		return OutsidePart{}, versions.Component{}, fmt.Errorf("%w: name the owner of the bridge: %w", ErrLabFault, err)
	}
	part.owner = secret[:bridge.OwnerLength]
	return part, versions.Component{Repository: host, Tag: port}, nil
}

func (m *Manager) ownImage(ctx context.Context, cluster, name, repository string, writeSource func(dir string) error) (versions.Component, error) {
	dir, err := os.MkdirTemp("", "area21-"+name+"-*")
	if err != nil {
		return versions.Component{}, fmt.Errorf("create %s folder: %w", name, err)
	}
	defer os.RemoveAll(dir)
	if err := writeSource(dir); err != nil {
		return versions.Component{}, err
	}
	image, err := m.outsideImage(ctx, OutsidePart{Build: dir})
	if err != nil {
		return versions.Component{}, fmt.Errorf("%w: %s: %w", ErrLabFault, name, err)
	}
	return m.loadImage(ctx, cluster, repository, image.ID)
}

func (m *Manager) loadImage(ctx context.Context, cluster, repository, id string) (versions.Component, error) {
	_, digest, _ := strings.Cut(id, ":")
	if len(digest) < outsideTagLength {
		return versions.Component{}, fmt.Errorf("docker gave no usable image id: %q", id)
	}
	// WHY: the tag names the exact content, so a node can never run an older build of the same name.
	component := versions.Component{Repository: repository, Tag: digest[:outsideTagLength]}
	if _, err := m.runner.Run(ctx, "docker", "tag", id, component.Image()); err != nil {
		return versions.Component{}, fmt.Errorf("tag image: %w", err)
	}
	if err := m.importMissing(ctx, cluster, component.Image()); err != nil {
		return versions.Component{}, err
	}
	return component, nil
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
		return 0, fmt.Errorf("%w: the image exposes %d ports, so set port in a part file or description", ErrInvalidPart, len(ports))
	}
	port, err := strconv.Atoi(ports[0])
	if err != nil {
		return 0, fmt.Errorf("%w: the image exposes port %q, so set port in a part file or description", ErrInvalidPart, ports[0])
	}
	return port, nil
}

func (m *Manager) importMissing(ctx context.Context, cluster, image string) error {
	nodes, err := m.clusterNodes(ctx, cluster)
	if err != nil {
		return err
	}
	lacking, err := m.nodesLacking(ctx, nodes, image, "")
	if err != nil || len(lacking) == 0 {
		return err
	}
	return m.importTo(ctx, cluster, nodes, image, "")
}

// ImportImage loads a local Docker image into every node of a k3d cluster, replacing one of the same name.
func (m *Manager) ImportImage(ctx context.Context, cluster, image string) error {
	nodes, err := m.clusterNodes(ctx, cluster)
	if err != nil {
		return err
	}
	out, err := m.runner.Run(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", image, err)
	}
	return m.importTo(ctx, cluster, nodes, image, strings.TrimSpace(string(out)))
}

func (m *Manager) importTo(ctx context.Context, cluster string, nodes []string, image, id string) error {
	// WHY: two k3d imports at once fail, or both report success and leave a node without the image, so they take turns and every node is asked.
	unlock, err := lockImports(ctx, cluster)
	if err != nil {
		return err
	}
	defer unlock()
	var failure error
	for range importAttempts {
		if _, err := m.runner.Run(ctx, "k3d", "image", "import", image, "-c", cluster); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("import %s: %w", image, err)
			}
			failure = fmt.Errorf("%w: import %s: %w", ErrLabFault, image, err)
			continue
		}
		lacking, err := m.nodesLacking(ctx, nodes, image, id)
		if err != nil || len(lacking) == 0 {
			return err
		}
		failure = fmt.Errorf("%w: %s was imported %d times but its nodes do not all have it: %s", ErrLabFault, image, importAttempts, strings.Join(lacking, ", "))
	}
	return failure
}

func (m *Manager) clusterNodes(ctx context.Context, cluster string) ([]string, error) {
	return k3dNodes(ctx, m.runner, cluster, "server", "agent")
}

func (m *Manager) nodesLacking(ctx context.Context, nodes []string, image, id string) ([]string, error) {
	ref := nodeReference(image)
	var lacking []string
	for _, node := range nodes {
		out, err := m.runner.Run(ctx, "docker", "exec", node, "ctr", "-n", "k8s.io", "images", "ls", "-q", "name=="+ref)
		if err != nil {
			return nil, fmt.Errorf("list images of node %s: %w", node, err)
		}
		if strings.TrimSpace(string(out)) != ref {
			lacking = append(lacking, node)
			continue
		}
		if id == "" {
			continue
		}
		same, err := m.nodeHolds(ctx, node, ref, id)
		if err != nil {
			return nil, err
		}
		if !same {
			lacking = append(lacking, node)
		}
	}
	return lacking, nil
}

// WHY: docker's id is the manifest digest with the containerd image store and the config digest without it https://docs.docker.com/engine/storage/containerd/
func (m *Manager) nodeHolds(ctx context.Context, node, ref, id string) (bool, error) {
	manifest, err := m.runner.Run(ctx, "docker", "exec", node, "ctr", "-n", "k8s.io", "images", "ls", "name=="+ref)
	if err != nil {
		return false, fmt.Errorf("list images of node %s: %w", node, err)
	}
	if slices.Contains(strings.Fields(string(manifest)), id) {
		return true, nil
	}
	config, err := m.runner.Run(ctx, "docker", "exec", node, "crictl", "inspecti", "-o", "go-template", "--template", "{{.status.id}}", ref)
	if err != nil {
		return false, fmt.Errorf("inspect %s on node %s: %w", ref, node, err)
	}
	return strings.TrimSpace(string(config)) == id, nil
}

// WHY: nodes store the full name, and docker leaves its own registry out of it https://pkg.go.dev/github.com/distribution/reference#ParseNormalizedNamed
func nodeReference(image string) string {
	host, _, hasPath := strings.Cut(image, "/")
	switch {
	case !hasPath:
		return "docker.io/library/" + image
	case strings.ContainsAny(host, ".:") || host == "localhost":
		return image
	}
	return "docker.io/" + image
}

func (o OutsidePart) readiness() string {
	if o.Health == "" {
		return fmt.Sprintf("port %d", o.Port)
	}
	return fmt.Sprintf("port %d at %s", o.Port, o.Health)
}

func (o OutsidePart) chartValues() ([]byte, error) {
	if o.Local != "" {
		return json.Marshal(map[string]any{"name": o.Name, "port": bridge.ClientPort, "metrics": o.Metrics, "tunnel": bridge.TunnelPort, "env": map[string]string{bridge.OwnerEnv: o.owner}})
	}
	return json.Marshal(map[string]any{
		"name": o.Name, "port": o.Port, "health": o.Health, "metrics": o.Metrics, "args": o.Args, "env": o.Env, "data": o.Data,
	})
}
