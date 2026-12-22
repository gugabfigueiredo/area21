package versions

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput Manifest
		expectedError  error
	}{
		{
			name: "valid manifest with pinned components - should parse all fields",
			input: `schemaVersion: 1
cluster:
  provider: k3d
  k3sImage: rancher/k3s:v1.32.2-k3s1
  containerdSocket: /run/k3s/containerd/containerd.sock
components:
  bitcoind:
    repository: bitcoin/bitcoin
    tag: "28.1"
    digest: sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    milestone: M1
`,
			expectedOutput: Manifest{
				SchemaVersion: 1,
				Cluster: Cluster{
					Provider:         "k3d",
					K3sImage:         "rancher/k3s:v1.32.2-k3s1",
					ContainerdSocket: "/run/k3s/containerd/containerd.sock",
				},
				Components: map[string]Component{
					"bitcoind": {
						Repository: "bitcoin/bitcoin",
						Tag:        "28.1",
						Digest:     "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
						Milestone:  "M1",
					},
				},
			},
		},
		{
			name:          "unsupported schema version - should reject manifest",
			input:         "schemaVersion: 2\ncomponents:\n  bitcoind:\n    repository: bitcoin/bitcoin\n    tag: '28.1'\n",
			expectedError: errors.New("invalid versions manifest: schemaVersion must be 1, got 2"),
		},
		{
			name:          "component uses uppercase LATEST tag - should reject floating tag",
			input:         "schemaVersion: 1\ncomponents:\n  bitcoind:\n    repository: bitcoin/bitcoin\n    tag: LATEST\n",
			expectedError: errors.New(`invalid versions manifest: bitcoind cannot use floating tag "LATEST"`),
		},
		{
			name:          "component tag contains helm set separator - should reject invalid OCI tag",
			input:         "schemaVersion: 1\ncomponents:\n  bitcoind:\n    repository: bitcoin/bitcoin\n    tag: 28.1,foo=bar\n",
			expectedError: errors.New(`invalid versions manifest: bitcoind tag "28.1,foo=bar" is not a valid OCI tag`),
		},
		{
			name:          "cluster k3sImage uses floating latest tag - should reject manifest",
			input:         "schemaVersion: 1\ncluster:\n  k3sImage: rancher/k3s:latest\ncomponents:\n  bitcoind:\n    repository: bitcoin/bitcoin\n    tag: '28.1'\n",
			expectedError: errors.New(`invalid versions manifest: cluster.k3sImage cannot use floating tag "latest"`),
		},
		{
			name:          "component digest is malformed - should reject manifest",
			input:         "schemaVersion: 1\ncomponents:\n  bitcoind:\n    repository: bitcoin/bitcoin\n    tag: '28.1'\n    digest: sha256:short\n",
			expectedError: errors.New(`invalid versions manifest: bitcoind digest "sha256:short" must match sha256:<64 hex chars>`),
		},
		{
			name:          "component repository has injection chars - should reject manifest",
			input:         "schemaVersion: 1\ncomponents:\n  bitcoind:\n    repository: bitcoin/bitcoin,evil=1\n    tag: '28.1'\n",
			expectedError: errors.New(`invalid versions manifest: bitcoind repository "bitcoin/bitcoin,evil=1" is not a valid OCI repository`),
		},
		{
			name:          "no components defined - should return validation error",
			input:         "schemaVersion: 1\ncomponents: {}\n",
			expectedError: errors.New("invalid versions manifest: at least one component is required"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := Parse([]byte(tc.input))
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestManifest_WithOverrides(t *testing.T) {
	base := Manifest{
		SchemaVersion: 1,
		Components: map[string]Component{
			"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1", Digest: "sha256:old", Milestone: "M1"},
			"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1", Milestone: "M1"},
		},
	}

	tt := []struct {
		name           string
		overrides      map[string]string
		expectedOutput Manifest
		expectedError  error
	}{
		{
			name:      "single component override - should replace tag, clear digest, and keep baseline untouched",
			overrides: map[string]string{"bitcoind": "30.2"},
			expectedOutput: Manifest{
				SchemaVersion: 1,
				Components: map[string]Component{
					"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "30.2", Milestone: "M1"},
					"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1", Milestone: "M1"},
				},
			},
		},
		{
			name:          "unknown component override - should return error",
			overrides:     map[string]string{"unknown": "1.0"},
			expectedError: errors.New("unknown component: unknown"),
		},
		{
			name:          "override sets floating main tag - should reject override",
			overrides:     map[string]string{"bitcoind": "main"},
			expectedError: errors.New(`invalid version override: bitcoind cannot use floating tag "main"`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := base.WithOverrides(tc.overrides)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, "28.1", base.Components["bitcoind"].Tag)
		})
	}
}

func TestParseOverride(t *testing.T) {
	type parsedOverride struct {
		Name string
		Tag  string
	}

	tt := []struct {
		name           string
		raw            string
		expectedOutput parsedOverride
		expectedError  error
	}{
		{
			name:           "valid component=tag pair - should split and trim",
			raw:            " bitcoind = 30.2 ",
			expectedOutput: parsedOverride{Name: "bitcoind", Tag: "30.2"},
		},
		{
			name:          "missing equals separator - should return error",
			raw:           "bitcoind",
			expectedError: errors.New(`invalid version override: expected component=tag, got "bitcoind"`),
		},
		{
			name:          "floating latest tag - should return error",
			raw:           "bitcoind=latest",
			expectedError: errors.New(`invalid version override: bitcoind cannot use floating tag "latest"`),
		},
		{
			name:          "tag with helm injection chars - should reject override",
			raw:           "bitcoind=30.2,extra=1",
			expectedError: errors.New(`invalid version override: bitcoind tag "30.2,extra=1" is not a valid OCI tag`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			name, tag, err := ParseOverride(tc.raw)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, parsedOverride{Name: name, Tag: tag})
		})
	}
}
