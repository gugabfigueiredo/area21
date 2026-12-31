package lab

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestObservabilityChart(t *testing.T) {
	render := func(t *testing.T, args ...string) string { return renderChart(t, "observability", args...) }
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
		assert.Equal(t, "^"+patterns[0][1]+"$", podOfDeployment.String(), "the list of open surfaces must name a part as the dashboard does")
		for _, pattern := range patterns {
			for pod, part := range map[string]string{
				"lnd-77dd56fd5f-2wjtc": "lnd", "nostr-rs-relay-6fc48f7475-qj5np": "nostr-rs-relay", "a-bcde-fghij-84bf4747-sh6ks": "a-bcde-fghij",
			} {
				output := regexp.MustCompile("^(?:" + pattern[1] + ")$").FindStringSubmatch(pod)
				require.Len(t, output, 2, pod)
				assert.Equal(t, part, output[1])
			}
			assert.NotRegexp(t, "^(?:"+pattern[1]+")$", "strfry-seed-v75mj")
			assert.NotRegexp(t, "^(?:"+pattern[1]+")$", "strfry-db-v75mj")
		}
	})
	t.Run("part without a known state - should not look up", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		output := strings.Join(strings.Fields(string(raw)), "")
		assert.Contains(t, output, `"match":"null+nan","result":{"text":"UNKNOWN","color":"#6e7077"`)
		assert.Contains(t, output, `{"id":"thresholds","value":{"mode":"absolute","steps":[{"color":"#6e7077","value":null}]}}`)
	})
	t.Run("monitoring - should be called by its own pods and the ingress controller only", func(t *testing.T) {
		rule := strings.Join(strings.Fields(render(t, "--show-only", "templates/networkpolicy.yaml")), " ")
		_, output, _ := strings.Cut(rule, " spec: ")
		assert.Equal(t, "podSelector: {} policyTypes: [Ingress] ingress: - from: - podSelector: {} "+
			"- from: - namespaceSelector: matchLabels: kubernetes.io/metadata.name: kube-system podSelector: matchLabels: app.kubernetes.io/name: traefik "+
			"ports: - port: 3000 protocol: TCP - port: 3100 protocol: TCP - port: 9090 protocol: TCP - port: 9091 protocol: TCP", output)
	})
	t.Run("loki - should take lines from this machine and not let it read", func(t *testing.T) {
		output := strings.Join(strings.Fields(render(t, "--show-only", "templates/loki.yaml")), " ")
		_, rules, _ := strings.Cut(output, "kind: Ingress")
		assert.Contains(t, rules, `spec: rules: - host: "loki.localhost" http: paths: - path: /loki/api/v1/push pathType: Exact backend: service: name: loki port: number: 3100`)
		assert.Equal(t, 1, strings.Count(rules, "path:"))
	})
	t.Run("history - should be limited, results by a longer time than logs", func(t *testing.T) {
		output := strings.Join(strings.Fields(render(t, "--show-only", "templates/loki-config.yaml", "--show-only", "templates/prometheus.yaml")), " ")
		assert.Contains(t, output, `retention_period: 7d retention_stream: - selector: '{record=~".+"}' priority: 1 period: 30d`)
		assert.Contains(t, output, `"--storage.tsdb.retention.time=7d" - "--storage.tsdb.retention.size=1600MB"`)
	})
	t.Run("test dashboards - should name every verdict and every light", func(t *testing.T) {
		for file, names := range map[string][]string{
			"area21-tests": {string(Passed), string(Failed), string(Inconclusive), "not finished"},
			"area21-run":   {string(Passed), string(Failed), string(Inconclusive), "not finished", string(lights.Watch), string(lights.Danger), string(lights.Harm), string(lights.Blind)},
			"area21-lab":   {string(lights.Watch), string(lights.Danger), string(lights.Harm), string(lights.Blind)},
		} {
			raw, err := os.ReadFile("../charts/observability/files/" + file + ".json")
			require.NoError(t, err)
			output := strings.Join(strings.Fields(string(raw)), "")
			for _, name := range names {
				name = strings.ReplaceAll(name, " ", "")
				assert.Contains(t, output, `"`+name+`":{"text":"`+strings.ToUpper(name)+`"`, file)
			}
		}
	})
	t.Run("log reader - should answer on the port the network rule check asks", func(t *testing.T) {
		assert.Contains(t, render(t, "--show-only", "templates/alloy.yaml"), "--server.http.listen-addr=0.0.0.0:"+logReaderPort+"\n")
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
		found := regexp.MustCompile(`source\s+= "(\w+)"\s+expression = "(.+)"`).FindAllSubmatch(raw, -1)
		require.Len(t, found, 2)
		for file, expected := range map[string]map[string]string{
			"a21-demo_a-bcde-fghij-84bf4747-sh6ks_0f281c34-d28c/relay/12.log": {"namespace": "a21-demo", "pod": "a-bcde-fghij-84bf4747-sh6ks", "part": "a-bcde-fghij", "container": "relay", "start": "12"},
			"a21-demo_strfry-seed-v75mj_0f281c34-d28c/c/0.log":                {"namespace": "a21-demo", "pod": "strfry-seed-v75mj", "part": "strfry-seed-v75mj", "container": "c", "start": "0"},
			"a21-demo_strfry-db-v75mj_0f281c34-d28c/c/0.log":                  {"namespace": "a21-demo", "pod": "strfry-db-v75mj", "part": "strfry-db-v75mj", "container": "c", "start": "0"},
			"a21-demo_chaos_0f281c34-d28c/c/0.log":                            {"namespace": "a21-demo", "pod": "chaos", "part": "chaos", "container": "c", "start": "0"},
		} {
			output := map[string]string{"filename": "/var/log/pods/" + file}
			for _, stage := range found {
				pattern := regexp.MustCompile(strings.ReplaceAll(string(stage[2]), `\\`, `\`))
				match := pattern.FindStringSubmatch(output[string(stage[1])])
				for i, name := range pattern.SubexpNames() {
					if name != "" && match != nil {
						output[name] = match[i]
					}
				}
			}
			delete(output, "filename")
			assert.Equal(t, expected, output)
		}
		assert.Contains(t, string(raw), "stage.cri { }")
		assert.Contains(t, string(raw), `url = "http://loki:3100/loki/api/v1/push"`)
		assert.Contains(t, string(raw), `values = { namespace = "", part = "", container = "" }`)
		assert.Contains(t, string(raw), `values = { pod = "", start = "" }`)
		assert.Contains(t, string(raw), `"/var/log/pods/a21-*_*/*/*.log"`)
	})
	t.Run("logs - should be kept as long as the metrics", func(t *testing.T) {
		assert.Contains(t, render(t, "--show-only", "templates/loki-config.yaml"), "retention_period: 7d\n")
		assert.Contains(t, render(t, "--show-only", "templates/loki-config.yaml"), "retention_enabled: true\n")
		assert.Contains(t, render(t, "--show-only", "templates/loki-config.yaml"), "delete_request_store: filesystem\n")
		assert.Contains(t, render(t, "--show-only", "templates/loki-config.yaml"), "max_line_size_truncate: true\n")
		assert.Contains(t, render(t, "--show-only", "templates/prometheus.yaml"), "--storage.tsdb.retention.time=7d\"")
		assert.Contains(t, render(t, "--show-only", "templates/grafana-provisioning.yaml"), "uid: loki\n")
	})
	t.Run("log store and every reader - should be watched", func(t *testing.T) {
		_, logs, _ := strings.Cut(render(t, "--show-only", "templates/prometheus-config.yaml"), "job_name: lab-logs")
		assert.Contains(t, logs, "regex: alloy|loki\n")
		assert.Contains(t, logs, "regex: loki_write_(sent|dropped)_entries_total\n")
	})
	t.Run("changed settings - should restart what reads them", func(t *testing.T) {
		assert.Contains(t, render(t, "--show-only", "templates/loki-config.yaml"), "kind: ConfigMap")
		for template, change := range map[string]string{"loki.yaml": "loki.retention=1d", "prometheus.yaml": "", "grafana.yaml": "", "alloy.yaml": ""} {
			raw, err := os.ReadFile("../charts/observability/templates/" + template)
			require.NoError(t, err)
			assert.Regexp(t, `checksum/\w+: \{\{ (include \(print \$\.Template\.BasePath "/\S+(config|provisioning)\.yaml"\) \.|\.Files\.Get "files/logs\.alloy") \| sha256sum \}\}`, string(raw), template)
			if change != "" {
				before, after := render(t, "--show-only", "templates/"+template), render(t, "--show-only", "templates/"+template, "--set", change)
				assert.NotEqual(t, before, after)
			}
		}
	})
	t.Run("logs panel - should follow the chosen parts and the search text", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		assert.Contains(t, string(raw), `{namespace=\"$lab\", part=~\"${part:regex}\"} |~ `+"`(?i)${search:regex}` | line_format `{{.part}} | {{__line__}}`"+`"`)
		assert.Contains(t, string(raw), `/d/area21-lab?var-lab=${lab}&var-part=${__value.raw}&${__url_time_range}`)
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
		require.Len(t, output.Panels[0].Targets, 9)
		for _, target := range output.Panels[0].Targets {
			if target.RefID != "State" {
				assert.Contains(t, target.Expr, `) and on (part) kube_deployment_spec_replicas{namespace="$lab"}`, target.RefID)
			}
		}
	})
	t.Run("part with a bitcoind of its own - should show its image and last exit apart from the node's", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		for _, metric := range []string{"kube_pod_container_info", "kube_pod_container_status_last_terminated_reason"} {
			assert.Contains(t, string(raw), metric+`{namespace=\"$lab\", container!=\"bitcoind\"}`)
			assert.Contains(t, string(raw), metric+`{namespace=\"$lab\", part=\"bitcoind\"}`)
			assert.Contains(t, string(raw), metric+`{namespace=\"$lab\", container=\"bitcoind\", part!=\"bitcoind\"}`)
		}
	})
	t.Run("open surfaces - should ask for what a scan publishes and drop what is older than the part", func(t *testing.T) {
		raw, err := os.ReadFile("../charts/observability/files/area21-lab.json")
		require.NoError(t, err)
		published, err := os.ReadFile("../verify/surfaces.go")
		require.NoError(t, err)
		for _, series := range []string{"area21_open_surface", "area21_surface_unseen", "area21_surface_scan_timestamp_seconds"} {
			assert.Contains(t, string(raw), series+`{lab=\"$lab\"}`)
			assert.Contains(t, string(published), "# TYPE "+series+" gauge")
		}
		_, panel, _ := strings.Cut(string(raw), `"title": "Open to anyone in the lab"`)
		panel, _, _ = strings.Cut(panel, `"transformations"`)
		assert.Equal(t, 3, strings.Count(panel, `(max by (part) (area21_surface_scan_timestamp_seconds{lab=\"$lab\"}) >= on (part) max by (part) (kube_pod_container_state_started{`))
		pods := strings.Count(panel, "kube_pod_container_")
		assert.Positive(t, pods)
		assert.Equal(t, pods, strings.Count(panel, `{namespace=\"$lab\", pod!~\"`+scannerName+`-.+\", part`), "the scanner is not a part")
		assert.Contains(t, string(raw), "NOT SCANNED since it last started: run a21 surfaces")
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
