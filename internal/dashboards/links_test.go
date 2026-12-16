package dashboards

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestExploreLinks(t *testing.T) {
	clicked := strings.NewReplacer(clickedValue, "run%2F1", "${__from}", "1000", "${__to}", "2000",
		"${ds_tempo}", "tempo-uid", "${ds_loki}", "loki-uid")
	for _, tc := range []struct {
		link       link
		datasource string
		field      string
		want       string
	}{
		{spansOfRun(clickedValue), "tempo-uid", "query", `{ span.session.id = "run/1" }`},
		{logsOfRun(clickedValue), "loki-uid", "expr", `{service_name="ember"} | session_id="run/1"`},
	} {
		raw := clicked.Replace(tc.link.URL)
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.link.Title, err)
		}
		if parsed.Path != "/explore" {
			t.Errorf("%s opens %s, want /explore", tc.link.Title, parsed.Path)
		}
		var panes map[string]struct {
			Datasource string            `json:"datasource"`
			Queries    []map[string]any  `json:"queries"`
			Range      map[string]string `json:"range"`
		}
		if err := json.Unmarshal([]byte(parsed.Query().Get("panes")), &panes); err != nil {
			t.Fatalf("%s: panes: %v", tc.link.Title, err)
		}
		pane := panes["a"]
		if pane.Datasource != tc.datasource || len(pane.Queries) != 1 || pane.Range["from"] != "1000" || pane.Range["to"] != "2000" {
			t.Fatalf("%s: pane %+v", tc.link.Title, pane)
		}
		if got := pane.Queries[0][tc.field]; got != tc.want {
			t.Errorf("%s: %s = %q, want %q", tc.link.Title, tc.field, got, tc.want)
		}
	}
}
