package lab

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestObservabilityChart(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	render := func(t *testing.T, args ...string) string {
		out, err := exec.Command("helm", append([]string{"template", "x", "../charts/observability"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	t.Run("every dashboard file - should be valid and reach grafana", func(t *testing.T) {
		files, err := filepath.Glob("../charts/observability/files/*.json")
		require.NoError(t, err)
		require.NotEmpty(t, files)
		grafana := render(t, "--show-only", "templates/grafana.yaml")
		for _, file := range files {
			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			var output struct {
				UID string `json:"uid"`
			}
			require.NoError(t, json.Unmarshal(raw, &output), file)
			assert.Equal(t, strings.TrimSuffix(filepath.Base(file), ".json"), output.UID)
			assert.Contains(t, grafana, "\n  "+filepath.Base(file)+": |\n")
		}
	})
	t.Run("prometheus - should only be allowed to read", func(t *testing.T) {
		rbac := render(t, "--show-only", "templates/rbac.yaml", "--show-only", "templates/kube-state-metrics.yaml")
		for _, forbidden := range []string{"nodes/proxy", "secrets", "create", "delete", "patch", "update", `"*"`} {
			assert.NotContains(t, rbac, forbidden)
		}
	})
	t.Run("prometheus - should be allowed to read the usage of each node", func(t *testing.T) {
		rbac := strings.Join(strings.Fields(render(t, "--show-only", "templates/rbac.yaml")), " ")
		assert.Contains(t, rbac, `resources: ["nodes"] verbs: ["get", "list", "watch"]`)
		assert.Contains(t, rbac, `resources: ["nodes/metrics"] verbs: ["get"]`)
		_, usage, _ := strings.Cut(render(t, "--show-only", "templates/prometheus-config.yaml"), "job_name: lab-usage")
		assert.Contains(t, usage, "- role: node\n")
	})
	t.Run("part label - should be the pod name without what kubernetes adds", func(t *testing.T) {
		config := render(t, "--show-only", "templates/prometheus-config.yaml")
		patterns := regexp.MustCompile(`source_labels: \[pod\]\s+regex: (\S+)\s+target_label: part`).FindAllStringSubmatch(config, -1)
		require.Len(t, patterns, 2)
		for _, pattern := range patterns {
			for pod, part := range map[string]string{
				"lnd-77dd56fd5f-2wjtc": "lnd", "nostr-rs-relay-6fc48f7475-qj5np": "nostr-rs-relay", "a-bcde-fghij-84bf4747-sh6ks": "a-bcde-fghij",
			} {
				output := regexp.MustCompile("^(?:" + pattern[1] + ")$").FindStringSubmatch(pod)
				require.Len(t, output, 2, pod)
				assert.Equal(t, part, output[1])
			}
		}
	})
	t.Run("part without a known state - should not look up", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		output := strings.Join(strings.Fields(string(raw)), "")
		assert.Contains(t, output, `"match":"null+nan","result":{"text":"UNKNOWN","color":"#6e7077"`)
		assert.Contains(t, output, `{"id":"thresholds","value":{"mode":"absolute","steps":[{"color":"#6e7077","value":null}]}}`)
	})
	t.Run("log reader - should only read, without rights in the cluster", func(t *testing.T) {
		reader := strings.Join(strings.Fields(render(t, "--show-only", "templates/alloy.yaml")), " ")
		for _, expected := range []string{
			"kind: DaemonSet", "automountServiceAccountToken: false", "allowPrivilegeEscalation: false", "readOnlyRootFilesystem: true",
			`drop: ["ALL"]`, "mountPath: /var/log/pods readOnly: true", "hostPath: path: /var/log/pods type: Directory",
		} {
			assert.Contains(t, reader, expected)
		}
		assert.Equal(t, 1, strings.Count(reader, "hostPath:"))
		assert.NotContains(t, reader, "privileged")
	})
	t.Run("log line - should carry the lab, the part and the start it came from", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/logs.alloy")
		require.NoError(t, err)
		found := regexp.MustCompile(`expression = "(.+)"`).FindSubmatch(raw)
		require.Len(t, found, 2)
		pattern := regexp.MustCompile(strings.ReplaceAll(string(found[1]), `\\`, `\`))
		match := pattern.FindStringSubmatch("/var/log/pods/a21-demo_a-bcde-fghij-84bf4747-sh6ks_0f281c34-d28c-4682-bdd4-4bfd7e27904b/relay/12.log")
		require.NotNil(t, match)
		output := map[string]string{}
		for i, name := range pattern.SubexpNames() {
			if name != "" {
				output[name] = match[i]
			}
		}
		assert.Equal(t, map[string]string{
			"namespace": "a21-demo", "pod": "a-bcde-fghij-84bf4747-sh6ks", "part": "a-bcde-fghij", "container": "relay", "start": "12",
		}, output)
		assert.Contains(t, string(raw), `values = { namespace = "", part = "", container = "" }`)
		assert.Contains(t, string(raw), `values = { pod = "", start = "" }`)
		assert.Contains(t, string(raw), `"/var/log/pods/a21-*_*/*/*.log"`)
	})
	t.Run("logs - should be kept as long as the metrics", func(t *testing.T) {
		assert.Contains(t, render(t, "--show-only", "templates/loki.yaml"), "retention_period: 7d\n")
		assert.Contains(t, render(t, "--show-only", "templates/loki.yaml"), "retention_enabled: true\n")
		assert.Contains(t, render(t, "--show-only", "templates/prometheus.yaml"), "--storage.tsdb.retention.time=7d\"")
		assert.Contains(t, render(t, "--show-only", "templates/grafana.yaml"), "uid: loki\n")
	})
	t.Run("removed part - should lose its row in every column", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		var output struct {
			Panels []struct {
				Type    string `json:"type"`
				Targets []struct {
					RefID string `json:"refId"`
					Expr  string `json:"expr"`
				} `json:"targets"`
			} `json:"panels"`
		}
		require.NoError(t, json.Unmarshal(raw, &output))
		require.Equal(t, "table", output.Panels[0].Type)
		require.Len(t, output.Panels[0].Targets, 7)
		for _, target := range output.Panels[0].Targets {
			if target.RefID != "State" {
				assert.Contains(t, target.Expr, `) and on (part) kube_deployment_spec_replicas{namespace="$lab"}`, target.RefID)
			}
		}
	})
	t.Run("lab dashboard - should only ask for series that are kept", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		kept := render(t, "--show-only", "templates/kube-state-metrics.yaml") + render(t, "--show-only", "templates/prometheus-config.yaml")
		for _, word := range strings.FieldsFunc(string(raw), func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') }) {
			if strings.HasPrefix(word, "kube_") || strings.HasPrefix(word, "container_") {
				assert.Contains(t, kept, word)
			}
		}
	})
}
