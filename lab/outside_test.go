package lab

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	relayImageID  = "sha256:0123456789abcdef0123456789abcdef"
	relayImageRef = "a21-part/my-relay:0123456789abcdef"
	twoNodes      = `[{"name":"n0","role":"server","runtimeLabels":{"k3d.cluster":"area21"}},{"name":"n1","role":"agent","runtimeLabels":{"k3d.cluster":"area21"}},` +
		`{"name":"lb","role":"loadbalancer","runtimeLabels":{"k3d.cluster":"area21"}},{"name":"other","role":"server","runtimeLabels":{"k3d.cluster":"dev"}}]`
)

func TestParseOutsidePart(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "My_Relay"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "strfry"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plain"), nil, 0o600))
	t.Chdir(dir)

	tt := []struct {
		name           string
		input          string
		file           string
		expectedOutput OutsidePart
		expectedError  string
	}{
		{name: "image with registry port and tag - should name the part after the image", input: "image:localhost:5000/me/my_relay:v1.2", expectedOutput: OutsidePart{Name: "my-relay", Role: RoleRelay, Image: "localhost:5000/me/my_relay:v1.2"}},
		{name: "image by digest - should name the part after the image", input: "image:ghcr.io/me/relay@sha256:ab", expectedOutput: OutsidePart{Name: "relay", Role: RoleRelay, Image: "ghcr.io/me/relay@sha256:ab"}},
		{name: "image named like a shipped part - should not take its name", input: "image:me/strfry:2", expectedOutput: OutsidePart{Name: "my-strfry", Role: RoleRelay, Image: "me/strfry:2"}},
		{name: "folder - should name the part after the folder", input: "build:./My_Relay", expectedOutput: OutsidePart{Name: "my-relay", Role: RoleRelay, Build: filepath.Join(dir, "My_Relay")}},
		{name: "image name starts with a digit - should make it an address", input: "image:me/123:2", expectedOutput: OutsidePart{Name: "my-123", Role: RoleRelay, Image: "me/123:2"}},
		{name: "part file name starts with a digit - should refuse", input: "p.yaml", file: "name: 2nd\nrole: relay\nimage: x\n", expectedError: `invalid part p.yaml: name "2nd" must start with a letter and have only lowercase letters, digits and dashes, at most 40 in all; set it in a part file or description`},
		{name: "folder named like a shipped part - should not take its name", input: "build:strfry", expectedOutput: OutsidePart{Name: "my-strfry", Role: RoleRelay, Build: filepath.Join(dir, "strfry")}},
		{
			name: "file with every field - should read them and find the folder next to the file", input: filepath.Join(dir, "sub", "part.yaml"),
			file: "name: my-relay\nrole: relay\nbuild: ../My_Relay\nport: 7000\nhealth: /up\nmetrics: /metrics\nargs: [--verbose]\nenv: {LEVEL: debug, SIZE: 3}\ndata: /data\n",
			expectedOutput: OutsidePart{
				Name: "my-relay", Role: RoleRelay, Build: filepath.Join(dir, "My_Relay"), Port: 7000, Health: "/up", Metrics: "/metrics",
				Args: []string{"--verbose"}, Env: map[string]string{"LEVEL": "debug", "SIZE": "3"}, Data: "/data",
			},
		},
		{name: "port on this machine - should reach it on loopback", input: "local:7000", expectedOutput: OutsidePart{Name: "local-relay", Role: RoleRelay, Local: "127.0.0.1:7000"}},
		{name: "address on this machine - should keep it", input: "local:localhost:7000", expectedOutput: OutsidePart{Name: "local-relay", Role: RoleRelay, Local: "localhost:7000"}},
		{name: "local part in a file - should read it", input: "l.yaml", file: "name: mine\nrole: relay\nlocal: \"7000\"\nhealth: /up\nmetrics: /m\n", expectedOutput: OutsidePart{Name: "mine", Role: RoleRelay, Local: "127.0.0.1:7000", Health: "/up", Metrics: "/m"}},
		{name: "local without a port - should refuse", input: "local:localhost", expectedError: `invalid part local:localhost: local "localhost" is not a port or host:port`},
		{name: "local with a url - should refuse", input: "local:ws://localhost:1", expectedError: `invalid part local:ws://localhost:1: local "ws://localhost:1" is not a port or host:port`},
		{name: "local port out of range - should refuse", input: "local:70000", expectedError: `invalid part local:70000: local "70000" is not a port or host:port`},
		{name: "local port zero - should refuse", input: "local:0", expectedError: `invalid part local:0: local "0" is not a port or host:port`},
		{name: "local port with a sign - should refuse", input: "local:+7000", expectedError: `invalid part local:+7000: local "+7000" is not a port or host:port`},
		{name: "empty local - should refuse", input: "local:", expectedError: "invalid part local:: give one of image, build (a folder) or local (a port on this machine)"},
		{name: "local next to an image - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nlocal: \"1\"\n", expectedError: "invalid part p.yaml: give one of image, build (a folder) or local (a port on this machine)"},
		{name: "local with settings for a container - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nlocal: \"1\"\nenv: {A: b}\n", expectedError: "invalid part p.yaml: a program on this machine is already running, so port, args, env and data cannot be set for it"},
		{name: "empty image - should refuse", input: "image:", expectedError: "invalid part image:: give one of image, build (a folder) or local (a port on this machine)"},
		{name: "empty folder - should refuse", input: "build:", expectedError: "invalid part build:: give one of image, build (a folder) or local (a port on this machine)"},
		{name: "image that looks like a flag - should refuse", input: "image:--help", expectedError: `invalid part image:--help: "--help" is not an image`},
		{name: "folder that does not exist - should refuse", input: "build:nope", expectedError: "invalid part: folder to build: stat " + dir + "/nope: no such file or directory"},
		{name: "folder that is a file - should refuse", input: "build:plain", expectedError: "invalid part: " + dir + "/plain is not a folder"},
		{name: "missing file - should refuse", input: "nope.yaml", expectedError: "read part file: open nope.yaml: no such file or directory"},
		{name: "misspelled field - should name it", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nprot: 1\n", expectedError: "invalid part p.yaml: yaml: unmarshal errors:\n  line 4: field prot not found in type lab.OutsidePart"},
		{name: "two parts in one file - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\n---\nname: b\n", expectedError: "invalid part p.yaml: a part file describes one part"},
		{name: "another role - should refuse", input: "p.yaml", file: "name: a\nrole: wallet\nimage: x\n", expectedError: `invalid part p.yaml: role "wallet" cannot be filled by your own part yet (valid: relay)`},
		{name: "image and folder - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nbuild: .\n", expectedError: "invalid part p.yaml: give one of image, build (a folder) or local (a port on this machine)"},
		{name: "no name - should refuse", input: "p.yaml", file: "role: relay\nimage: x\n", expectedError: `invalid part p.yaml: name "" must start with a letter and have only lowercase letters, digits and dashes, at most 40 in all; set it in a part file or description`},
		{name: "name of a shipped part - should refuse", input: "p.yaml", file: "name: cln\nrole: relay\nimage: x\n", expectedError: `invalid part p.yaml: name "cln" is taken by area21`},
		{name: "name of the scorecard baseline - should refuse", input: "p.yaml", file: "name: baseline\nrole: relay\nimage: x\n", expectedError: `invalid part p.yaml: name "baseline" is taken by area21`},
		{name: "port out of range - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nport: 70000\n", expectedError: "invalid part p.yaml: port 70000 is out of range"},
		{name: "port with a fraction - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nport: 7777.9\nenv: {RATE: 1.5}\n", expectedError: "invalid part p.yaml: line 4: 7777.9 is not a plain whole number, such as 21; put it in quotes if it is text"},
		{name: "health without a slash - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nhealth: up\n", expectedError: `invalid part p.yaml: health "up" must be a path that starts with /`},
		{name: "metrics without a slash - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nmetrics: m\n", expectedError: `invalid part p.yaml: metrics "m" must be a path that starts with /`},
		{name: "data over the whole container - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\ndata: /..\n", expectedError: `invalid part p.yaml: data "/.." must be a folder inside the container, such as /data`},
		{name: "invalid env name - should refuse", input: "p.yaml", file: "name: a\nrole: relay\nimage: x\nenv: {'A B': c}\n", expectedError: `invalid part p.yaml: env name "A B" is not valid`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			if tc.file != "" {
				require.NoError(t, os.MkdirAll(filepath.Dir(tc.input), 0o755))
				require.NoError(t, os.WriteFile(tc.input, []byte(tc.file), 0o600))
			}
			output, err := parseOutsidePart(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestNewParts_Outside(t *testing.T) {
	output, err := NewParts("zap", "image:me/my-relay:1", "lnd", "cln", "bitcoind")
	require.NoError(t, err)
	assert.Equal(t, "bitcoind,cln,lnd,my-relay,zap", output.String())
	assert.Equal(t, "my-relay", output.Filling(RoleRelay))
	assert.Equal(t, []OutsidePart{{Name: "my-relay", Role: RoleRelay, Image: "me/my-relay:1"}}, output.Outside())

	_, err = NewParts("strfry", "image:me/my-relay:1")
	require.EqualError(t, err, "invalid parts: a lab starts with one relay, got strfry and my-relay; add the others to the running lab")
}

func TestResolveParts_Outside(t *testing.T) {
	own := RelayVariant("image:me/my-relay:1")
	tt := []struct {
		name          string
		input         UpOptions
		expectedParts string
		expectedRelay RelayVariant
		expectedError string
	}{
		{name: "profile with a relay - should put yours in its place", input: UpOptions{Profile: ProfileCore, Relay: own}, expectedParts: "bitcoind,cln,my-relay", expectedRelay: "my-relay"},
		{name: "required login - should leave it to your relay", input: UpOptions{Profile: ProfileNostr, Relay: own, RequireAuth: true}, expectedParts: "my-relay", expectedRelay: "my-relay"},
		{name: "profile without a relay - should refuse", input: UpOptions{Profile: ProfileBitcoin, Relay: own}, expectedError: "invalid parts: profile bitcoin has no relay, so image:me/my-relay:1 would not be used"},
		{name: "empty profile - should refuse", input: UpOptions{Relay: own}, expectedError: "invalid parts: profile none has no relay, so image:me/my-relay:1 would not be used"},
		{name: "required login next to a wallet - should refuse", input: UpOptions{Profile: ProfileNWC, Relay: own, RequireAuth: true}, expectedError: "invalid relay option: --require-auth does not work with profile nwc: its services cannot log in to a relay"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := resolveParts(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedParts, output.Parts.String())
			assert.Equal(t, tc.expectedRelay, output.Relay)
		})
	}
}

func TestManager_PrepareOutsideParts(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	const (
		inspect   = "docker image inspect me/my-relay:1"
		inspectID = "docker image inspect " + relayImageID
		pull      = "docker pull --quiet me/my-relay:1"
		build     = "env BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker build --quiet /src"
		tag       = "docker tag " + relayImageID + " " + relayImageRef
		list      = "k3d node list -o json"
		load      = "k3d image import " + relayImageRef + " -c area21"
		onN0      = "docker exec n0 ctr -n k8s.io images ls -q name==docker.io/" + relayImageRef
		onN1      = "docker exec n1 ctr -n k8s.io images ls -q name==docker.io/" + relayImageRef
		there     = "docker.io/" + relayImageRef + "\n"
		image     = `[{"Id":"` + relayImageID + `","Config":{"ExposedPorts":{"7000/tcp":{},"7001/udp":{}}}}]`
		twoPorts  = `[{"Id":"` + relayImageID + `","Config":{"ExposedPorts":{"1/tcp":{},"2/tcp":{}}}}]`
		noPort    = `[{"Id":"` + relayImageID + `","Config":{}}]`
	)
	refused := errors.New("refused")
	fromImage := OutsidePart{Name: "my-relay", Role: RoleRelay, Image: "me/my-relay:1"}
	fromFolder := OutsidePart{Name: "my-relay", Role: RoleRelay, Build: "/src"}
	withPort := OutsidePart{Name: "my-relay", Role: RoleRelay, Image: "me/my-relay:1", Port: 9}

	tt := []struct {
		name          string
		part          OutsidePart
		context       string
		taken         bool
		replies       map[string][]scriptedReply
		expectedPort  int
		expectedCalls []string
		expectedError string
		expectedFault bool
	}{
		{
			name: "image on every node - should not import it again", part: fromImage, expectedPort: 7000,
			replies:       map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: twoNodes}}, onN0: {{out: there}}, onN1: {{out: there}}},
			expectedCalls: []string{inspect, inspect, tag, list, onN0, onN1},
		},
		{
			name: "image not on this machine - should pull it, then import it", part: fromImage, expectedPort: 7000,
			replies:       map[string][]scriptedReply{inspect: {{err: refused}, {out: image}}, list: {{out: twoNodes}}, onN0: {{}, {out: there}}, onN1: {{}, {out: there}}},
			expectedCalls: []string{inspect, pull, inspect, tag, list, onN0, onN1, load, onN0, onN1},
		},
		{
			name: "folder - should build it", part: fromFolder, expectedPort: 7000,
			replies:       map[string][]scriptedReply{build: {{out: relayImageID + "\n"}}, inspectID: {{out: image}}, list: {{out: twoNodes}}, onN0: {{out: there}}, onN1: {{out: there}}},
			expectedCalls: []string{build, inspectID, tag, list, onN0, onN1},
		},
		{
			name: "import skips one node at first - should import again", part: withPort, expectedPort: 9,
			replies:       map[string][]scriptedReply{inspect: {{out: twoPorts}}, list: {{out: twoNodes}}, onN0: {{out: there}}, onN1: {{}, {}, {out: there}}},
			expectedCalls: []string{inspect, inspect, tag, list, onN0, onN1, load, onN0, onN1, load, onN0, onN1},
		},
		{
			name: "import never reaches one node - should blame the lab", part: withPort, expectedFault: true,
			replies:       map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: twoNodes}}, onN0: {{out: there}}},
			expectedError: "prepare my-relay: the lab itself failed: " + relayImageRef + " was imported 3 times but its nodes do not all have it: n1",
		},
		{
			name: "node lists other images - should not count them", part: withPort, expectedFault: true,
			replies:       map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: twoNodes}}, onN0: {{out: there}}, onN1: {{out: "docker.io/a21-part/other:1\n"}}},
			expectedError: "prepare my-relay: the lab itself failed: " + relayImageRef + " was imported 3 times but its nodes do not all have it: n1",
		},
		{
			name: "import fails - should blame the lab", part: withPort, expectedFault: true,
			replies:       map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: twoNodes}}, load: {{err: refused}}},
			expectedError: "prepare my-relay: the lab itself failed: import " + relayImageRef + ": refused",
		},
		{
			name: "import fails once - should try again", part: withPort, expectedPort: 9,
			replies:       map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: twoNodes}}, load: {{err: refused}, {}}, onN0: {{}, {out: there}}, onN1: {{out: there}}},
			expectedCalls: []string{inspect, inspect, tag, list, onN0, onN1, load, load, onN0, onN1},
		},
		{name: "image nowhere - should say so", part: fromImage, replies: map[string][]scriptedReply{inspect: {{err: refused}}, pull: {{err: refused}}}, expectedError: "prepare my-relay: image is not on this machine and cannot be pulled: refused"},
		{name: "folder does not build - should say so", part: fromFolder, replies: map[string][]scriptedReply{build: {{err: refused}}}, expectedError: "prepare my-relay: build image: refused"},
		{name: "pulled image cannot be inspected - should say so", part: fromImage, replies: map[string][]scriptedReply{inspect: {{}, {err: refused}}}, expectedError: "prepare my-relay: inspect image: refused"},
		{name: "docker answers with something else - should say so", part: fromImage, replies: map[string][]scriptedReply{inspect: {{out: "what"}}}, expectedError: "prepare my-relay: decode image me/my-relay:1: invalid character 'w' looking for beginning of value"},
		{name: "docker lists no image - should say so", part: fromImage, replies: map[string][]scriptedReply{inspect: {{out: "[]"}}}, expectedError: "prepare my-relay: docker knows 0 images as me/my-relay:1"},
		{name: "image without an id - should say so", part: withPort, replies: map[string][]scriptedReply{inspect: {{out: `[{"Id":"sha256:abc"}]`}}}, expectedError: `prepare my-relay: docker gave no usable image id: "sha256:abc"`},
		{name: "image with two ports - should ask for one", part: fromImage, replies: map[string][]scriptedReply{inspect: {{out: twoPorts}}}, expectedError: "prepare my-relay: invalid part: the image exposes 2 ports, so set port in a part file or description"},
		{name: "image without a port - should ask for one", part: fromImage, replies: map[string][]scriptedReply{inspect: {{out: noPort}}}, expectedError: "prepare my-relay: invalid part: the image exposes 0 ports, so set port in a part file or description"},
		{name: "image cannot be tagged - should say so", part: withPort, replies: map[string][]scriptedReply{inspect: {{out: image}}, tag: {{err: refused}}}, expectedError: "prepare my-relay: tag image: refused"},
		{name: "nodes cannot be listed - should say so", part: withPort, replies: map[string][]scriptedReply{inspect: {{out: image}}, list: {{err: refused}}}, expectedError: "prepare my-relay: list nodes of area21: refused"},
		{name: "node list is broken - should say so", part: withPort, replies: map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: "what"}}}, expectedError: "prepare my-relay: decode nodes of area21: invalid character 'w' looking for beginning of value"},
		{name: "cluster is not on this machine - should say so", part: withPort, replies: map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: "[]"}}}, expectedError: "prepare my-relay: k3d cluster area21 has no nodes on this machine"},
		{name: "node cannot be asked - should say so", part: withPort, replies: map[string][]scriptedReply{inspect: {{out: image}}, list: {{out: twoNodes}}, onN0: {{err: refused}}}, expectedError: "prepare my-relay: list images of node n0: refused"},
		{name: "cluster that is not k3d - should refuse", part: withPort, context: "prod", expectedError: `a part of your own needs a local k3d cluster, and context "prod" is not one`},
		{name: "name of another component - should refuse", part: withPort, taken: true, expectedError: `invalid part: name "my-relay" is taken in versions.yaml; set another in a part file or description`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			strfry := versions.Component{Repository: "dockurr/strfry", Tag: "1.0.4"}
			manifest := versions.Manifest{Components: map[string]versions.Component{"strfry": strfry}}
			if tc.taken {
				manifest.Components["my-relay"] = strfry
			}
			runner := &scriptedRunner{replies: tc.replies}
			input := UpOptions{Parts: Parts{{Name: "my-relay", Role: RoleRelay, Outside: &tc.part}}, Manifest: manifest}
			output, err := NewManager(runner, Options{Context: tc.context}).prepareOutsideParts(context.Background(), kc, input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				assert.Equal(t, tc.expectedFault, errors.Is(err, ErrLabFault))
				assert.Equal(t, UpOptions{}, output)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedCalls, runner.calls)
			assert.Equal(t, tc.expectedPort, output.Parts[0].Outside.Port)
			assert.Equal(t, map[string]versions.Component{"strfry": strfry, "my-relay": {Repository: "a21-part/my-relay", Tag: "0123456789abcdef"}}, output.Manifest.Components)
			assert.Equal(t, map[string]versions.Component{"strfry": strfry}, manifest.Components)
			assert.Same(t, &tc.part, input.Parts[0].Outside)
		})
	}
}

func TestManager_ImportMissing_AtOnce(t *testing.T) {
	useTempCache(t)
	runner := &importRunner{present: map[string]bool{}}
	var wg sync.WaitGroup
	for _, image := range []string{"a21-part/a:1", "a21-part/b:1", "a21-part/c:1"} {
		wg.Go(func() {
			assert.NoError(t, NewManager(runner, Options{}).importMissing(context.Background(), "area21", image))
		})
	}
	wg.Wait()
	assert.Equal(t, 3, runner.imports)
	assert.Equal(t, 1, runner.mostAtOnce)
}

func TestManager_ImportImage(t *testing.T) {
	const (
		ref      = "ghcr.io/me/relay:0.2.0"
		inspect  = "docker image inspect --format {{.Id}} " + ref
		list     = "k3d node list -o json"
		load     = "k3d image import " + ref + " -c area21"
		present  = "docker exec n0 ctr -n k8s.io images ls -q name==" + ref
		manifest = "docker exec n0 ctr -n k8s.io images ls name==" + ref
		config   = "docker exec n0 crictl inspecti -o go-template --template {{.status.id}} " + ref
		node     = `[{"name":"n0","role":"server","runtimeLabels":{"k3d.cluster":"area21"}}]`
		row      = "REF TYPE DIGEST\n" + ref + " application/x sha256:new 9.7 MiB\n"
	)
	found := func(more map[string][]scriptedReply) map[string][]scriptedReply {
		replies := map[string][]scriptedReply{inspect: {{out: "sha256:new\n"}}, list: {{out: node}}, present: {{out: ref + "\n"}}}
		maps.Copy(replies, more)
		return replies
	}
	refused := errors.New("refused")
	tt := []struct {
		name          string
		replies       map[string][]scriptedReply
		expectedCalls []string
		expectedError string
	}{
		{name: "node holds the same manifest - should import once", replies: found(map[string][]scriptedReply{manifest: {{out: row}}}), expectedCalls: []string{list, inspect, load, present, manifest}},
		{name: "docker names the image by its config - should compare that", replies: found(map[string][]scriptedReply{manifest: {{out: "x"}}, config: {{out: "sha256:new\n"}}}), expectedCalls: []string{list, inspect, load, present, manifest, config}},
		{
			name: "node keeps an older image of the same name - should not pass it off as the new one", replies: found(map[string][]scriptedReply{manifest: {{out: "x"}}, config: {{out: "sha256:old"}}}),
			expectedCalls: []string{list, inspect, load, present, manifest, config, load, present, manifest, config, load, present, manifest, config},
			expectedError: "the lab itself failed: " + ref + " was imported 3 times but its nodes do not all have it: n0",
		},
		{name: "image was never built - should say so", replies: found(map[string][]scriptedReply{inspect: {{err: refused}}}), expectedCalls: []string{list, inspect}, expectedError: "inspect " + ref + ": refused"},
		{name: "node cannot be asked for the manifest - should say so", replies: found(map[string][]scriptedReply{manifest: {{err: refused}}}), expectedCalls: []string{list, inspect, load, present, manifest}, expectedError: "list images of node n0: refused"},
		{name: "node cannot be asked for the config - should say so", replies: found(map[string][]scriptedReply{config: {{err: refused}}}), expectedCalls: []string{list, inspect, load, present, manifest, config}, expectedError: "inspect " + ref + " on node n0: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			useTempCache(t)
			runner := &scriptedRunner{replies: tc.replies}
			err := NewManager(runner, Options{}).ImportImage(context.Background(), "area21", ref)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedCalls, runner.calls)
		})
	}
}

func TestNodeReference(t *testing.T) {
	tt := []struct{ name, input, expectedOutput string }{
		{name: "registry with a dot - should stay", input: "ghcr.io/me/relay:1", expectedOutput: "ghcr.io/me/relay:1"},
		{name: "registry with a port - should stay", input: "registry:5000/relay:1", expectedOutput: "registry:5000/relay:1"},
		{name: "localhost - should stay", input: "localhost/relay:1", expectedOutput: "localhost/relay:1"},
		{name: "docker hub user - should get the registry", input: "a21-part/relay:1", expectedOutput: "docker.io/a21-part/relay:1"},
		{name: "docker hub image - should get the registry and library", input: "relay:1", expectedOutput: "docker.io/library/relay:1"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.expectedOutput, nodeReference(tc.input)) })
	}
}

func TestManager_ImportMissing_Interrupted(t *testing.T) {
	useTempCache(t)
	unlock, err := lockImports(context.Background(), "area21")
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	runner := &importRunner{present: map[string]bool{}}
	err = NewManager(runner, Options{}).importMissing(ctx, "area21", "a21-part/a:1")
	require.EqualError(t, err, "wait for the import-area21 lock: context deadline exceeded")
	assert.Zero(t, runner.imports)
}

func TestManager_PrepareOutsideParts_UnderAnotherName(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	input := UpOptions{Parts: Parts{{Name: "strfry", Component: "my-relay", Role: RoleRelay, Outside: &OutsidePart{Name: "my-relay", Role: RoleRelay, Image: "me/my-relay:1", Port: 9}}}}
	there := []scriptedReply{{out: "docker.io/" + relayImageRef + "\n"}}
	runner := &scriptedRunner{replies: map[string][]scriptedReply{
		"docker image inspect me/my-relay:1": {{out: `[{"Id":"` + relayImageID + `"}]`}},
		"k3d node list -o json":              {{out: twoNodes}},
		"docker exec n0 ctr -n k8s.io images ls -q name==docker.io/" + relayImageRef: there,
		"docker exec n1 ctr -n k8s.io images ls -q name==docker.io/" + relayImageRef: there,
	}}
	output, err := NewManager(runner, Options{}).prepareOutsideParts(context.Background(), kc, input)
	require.NoError(t, err)
	assert.Equal(t, map[string]versions.Component{"my-relay": parseImage(relayImageRef)}, output.Manifest.Components)
	assert.Equal(t, []string{"my-relay"}, output.Parts.Components())
	assert.Equal(t, "strfry", output.Parts.String())
}

func TestManager_PrepareOutsideParts_ShippedOnly(t *testing.T) {
	runner := &scriptedRunner{}
	input := UpOptions{Parts: mustParts("bitcoind", "strfry")}
	output, err := NewManager(runner, Options{Context: "prod"}).prepareOutsideParts(context.Background(), "/nope", input)
	require.NoError(t, err)
	assert.Equal(t, input, output)
	assert.Empty(t, runner.calls)
}

func TestManager_InstallRelay_Outside(t *testing.T) {
	part := OutsidePart{Name: "my-relay", Role: RoleRelay, Image: "me/my-relay:1", Port: 9, Env: map[string]string{"A": `x,y={"z"}`}}
	opts := UpOptions{
		Relay: "my-relay", ChartsFS: fstest.MapFS{},
		Parts:    Parts{{Name: "my-relay", Role: RoleRelay, Outside: &part}},
		Manifest: versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}, "my-relay": {Repository: "a21-part/my-relay", Tag: "0123456789abcdef"}}},
	}
	runner := &scriptedRunner{replies: map[string][]scriptedReply{strings.Replace(nameServerCall, " kc ", " /tmp/kc.yaml ", 1): {{out: readyNetwork}}}}
	_, err := deployAll(NewManager(runner, Options{}), context.Background(), "/tmp/kc.yaml", "a21-demo", "demo", opts)
	require.NoError(t, err)
	assert.Contains(t, runner.calls[0], "helm upgrade --install lab-dns ", "network of the lab - should be there before any part")
	call := runner.calls[len(runner.calls)-1]
	assert.Contains(t, call, "--set-string dns.server=10.43.0.53 --set-string dns.domain=example.com")
	assert.Contains(t, call, "variant=my-relay")
	assert.Contains(t, call, "image.repository=a21-part/my-relay --set-string image.tag=0123456789abcdef")
	assert.Contains(t, call, `--set-string image.pullPolicy=Never --set-json outside={"args":null,"data":"","env":{"A":"x,y={\"z\"}"},"health":"","metrics":"","name":"my-relay","port":9}`)
}

func TestManager_InstallRelay_NeverAnswers(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	const deaf = `{"items":[{"status":{"containerStatuses":[{"state":{"running":{"startedAt":"2026-12-23T11:57:00Z"}}}]}}]}`
	mine := OutsidePart{Name: "my-relay", Role: RoleRelay, Port: 9}
	withHealth := OutsidePart{Name: "my-relay", Role: RoleRelay, Port: 9, Health: "/up"}
	tt := []struct {
		name          string
		part          *OutsidePart
		pods          string
		expectedError string
	}{
		{name: "nothing listens on the port - should name the port", part: &mine, pods: deaf, expectedError: "start my-relay: my-relay runs, but never answered on port 9: timed out"},
		{name: "health path never answers - should name the path too", part: &withHealth, pods: deaf, expectedError: "start my-relay: my-relay runs, but never answered on port 9 at /up: timed out"},
		{name: "relay is ready - should not claim it never answered", part: &mine, pods: strings.Replace(deaf, `{"state"`, `{"ready":true,"state"`, 1), expectedError: "start my-relay: timed out"},
		{name: "relay is restarting - should not claim it runs", part: &mine, pods: `{"items":[{"status":{"containerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`, expectedError: "start my-relay: timed out"},
		{name: "relay only just started - should blame the lab", part: &mine, pods: strings.Replace(deaf, "11:57:00", "11:59:30", 1), expectedError: "start my-relay: the lab itself failed: my-relay had only just started: timed out"},
		{name: "shipped relay - should keep its message", pods: deaf, expectedError: "helm install my-relay: timed out"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &rolloutRunnerStub{pods: tc.pods, helmErr: errors.New("timed out")}
			opts := UpOptions{
				Relay: "my-relay", Parts: Parts{{Name: "my-relay", Role: RoleRelay, Outside: tc.part}},
				Manifest: versions.Manifest{Components: map[string]versions.Component{"my-relay": {Repository: "r", Tag: "1"}}},
			}
			err := NewManager(runner, Options{Now: func() time.Time { return now }}).installRelay(context.Background(), "/tmp/kc.yaml", "a21-demo", "demo", labCharts{root: "/charts"}, string(opts.Relay), opts)
			require.EqualError(t, err, tc.expectedError)
		})
	}
}

func TestNostrRelayChart_Outside(t *testing.T) {
	render := func(t *testing.T, part OutsidePart) string {
		values, err := part.chartValues()
		require.NoError(t, err)
		out := renderChart(t, "nostr-relay", "--set-string", "name="+part.Name, "--set-string", "variant="+part.Name,
			"--set-string", "image.pullPolicy=Never", "--set-json", "outside="+string(values), "--show-only", "templates/deployment.yaml")
		return strings.Join(strings.Fields(out), " ")
	}
	t.Run("every field set - should pass each to the pod unchanged", func(t *testing.T) {
		output := render(t, OutsidePart{Name: "my-relay", Port: 9, Health: "/up", Metrics: "/m", Args: []string{"--a=1,2", "b c"}, Env: map[string]string{"A": `x,y={"z"} \ é`}, Data: "/data"})
		for _, expected := range []string{
			`prometheus.io/scrape: "true" prometheus.io/port: "9" prometheus.io/path: "/m"`,
			"area21.dev/relay-variant: \"my-relay\"", "enableServiceLinks: false", "imagePullPolicy: Never",
			`args: ["--a=1,2","b c"]`, "containerPort: 9", `- name: "A" value: "x,y={\"z\"} \\ é"`,
			`- name: data mountPath: "/data"`, `httpGet: path: "/up" port: ws`, "volumes: - name: data persistentVolumeClaim: claimName: my-relay-data", "strategy: type: Recreate",
		} {
			assert.Contains(t, output, expected)
		}
	})
	t.Run("names YAML reads as something else - should keep them text", func(t *testing.T) {
		output := render(t, OutsidePart{Name: "123", Port: 9, Env: map[string]string{"NO": "1"}})
		assert.Equal(t, 2, strings.Count(output, `area21.dev/relay-variant: "123"`))
		assert.Contains(t, output, `- name: "NO" value: "1"`)
	})
	t.Run("program on this machine - should run the bridge and wait for its tunnel port", func(t *testing.T) {
		output := render(t, OutsidePart{Name: "mine", Local: "127.0.0.1:9", Health: "/up"})
		assert.Contains(t, output, "ports: - name: ws containerPort: 7777 - name: tunnel containerPort: 7070")
		assert.Contains(t, output, "readinessProbe: tcpSocket: port: tunnel")
	})
	t.Run("only a port - should wait for the port and add nothing else", func(t *testing.T) {
		output := render(t, OutsidePart{Name: "my-relay", Port: 9})
		assert.Contains(t, output, "readinessProbe: tcpSocket: port: ws")
		for _, unexpected := range []string{"annotations:", "args:", "env:", "volumes:", "volumeMounts:"} {
			assert.NotContains(t, output, unexpected)
		}
	})
}

func TestManager_DeployParts_EveryRole(t *testing.T) {
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	for _, name := range PartNames() {
		manifest.Components[name] = versions.Component{Repository: "me/" + name, Tag: "1"}
	}
	runner := &execRunnerStub{replies: lightningReplies, overrides: map[string]string{readInvoiceMacaroon: "\x03", bakeWalletMacaroon: "0304\n"}, failOn: "helm alby-hub"}
	_, err := deployAll(NewManager(runner, Options{}), context.Background(), "/tmp/kc.yaml", "a21-demo", "demo",
		UpOptions{Parts: mustParts("bitcoind", "cln", "lnd", "khatru", "zap", "alby-hub"), Relay: RelayKhatru, Wallet: WalletAlbyHub, Manifest: manifest, ChartsFS: fstest.MapFS{}})
	require.EqualError(t, err, "helm install alby-hub: refused")
	assert.ElementsMatch(t, []string{"bitcoind", "cln-alice", "cln-bob", "lnd", "khatru", "zap", "alby-hub"}, runner.releases)
}

func TestManager_StartPortForwards(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\necho \"Forwarding from 127.0.0.1:${last#0:} -> ${last#0:}\"\nexec sleep 30\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	bitcoind := Endpoints{BitcoindRPC: "http://127.0.0.1:18443", BitcoindZMQBlock: "tcp://127.0.0.1:28332", BitcoindZMQTx: "tcp://127.0.0.1:28333"}
	everything := bitcoind
	everything.CLNAliceREST, everything.CLNBobREST = "http://127.0.0.1:7171", "http://127.0.0.1:7171"
	everything.LNDGRPC, everything.LNDREST = "127.0.0.1:10009", "https://127.0.0.1:8080"
	everything.NostrRelayWS, everything.NostrRelayHTTP = "ws://127.0.0.1:7777", "http://127.0.0.1:7777"
	everything.ZapHTTP = "http://127.0.0.1:8080"
	withRelay := bitcoind
	withRelay.NostrRelayWS, withRelay.NostrRelayHTTP = "ws://127.0.0.1:7777", "http://127.0.0.1:7777"

	t.Run("relay on this machine - should tell the tunnel when the checks lose their port-forward", func(t *testing.T) {
		env := Env{Parts: mustParts("bitcoind", "khatru"), link: &localLink{tunnel: &tunnel{cancel: func() {}, forward: &forwarderStub{}}}}
		require.NoError(t, NewManager(&scriptedRunner{}, Options{}).startPortForwards(context.Background(), "/tmp/kc.yaml", "a21-demo", &env))
		ended := env.link.tunnel.checks
		assert.True(t, env.forwarder.procs[len(env.forwarder.procs)-1].done == ended, "the tunnel follows another port-forward")
		select {
		case <-ended:
			t.Fatal("ended too early")
		default:
		}
		require.NoError(t, env.Close())
		<-ended
	})

	tt := []struct {
		name           string
		parts          Parts
		expectedOutput Endpoints
	}{
		{name: "bitcoind and a relay - should reach both", parts: mustParts("bitcoind", "khatru"), expectedOutput: withRelay},
		{name: "nodes that traded places - should not look for the default ones", parts: mustParts("bitcoind", "shop-node=lnd", "wallet-node=cln", "khatru"), expectedOutput: withRelay},
		{name: "every role filled - should reach them all", parts: mustParts("bitcoind", "cln", "lnd", "khatru", "zap", "alby-hub"), expectedOutput: everything},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			env := Env{Parts: tc.parts}
			err := NewManager(&scriptedRunner{}, Options{}).startPortForwards(context.Background(), "/tmp/kc.yaml", "a21-demo", &env)
			defer env.Close()
			require.NoError(t, err)
			assert.Equal(t, tc.expectedOutput, env.Endpoints)
		})
	}
}

type scriptedReply struct {
	out string
	err error
}

type scriptedRunner struct {
	Runner
	mu      sync.Mutex
	replies map[string][]scriptedReply
	calls   []string
}

func (r *scriptedRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, call)
	replies := r.replies[call]
	if len(replies) == 0 {
		return nil, nil
	}
	if len(replies) > 1 {
		r.replies[call] = replies[1:]
	}
	return []byte(replies[0].out), replies[0].err
}

func useTempCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

type importRunner struct {
	Runner
	mu         sync.Mutex
	present    map[string]bool
	imports    int
	running    int
	mostAtOnce int
}

func (r *importRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case name == "k3d" && args[0] == "node":
		return []byte(twoNodes), nil
	case name == "docker":
		ref := strings.TrimPrefix(args[len(args)-1], "name==")
		if r.present[ref] {
			return []byte(ref), nil
		}
		return nil, nil
	}
	r.imports++
	r.running++
	r.mostAtOnce = max(r.mostAtOnce, r.running)
	r.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	r.mu.Lock()
	r.running--
	r.present["docker.io/"+args[2]] = true
	return nil, nil
}
