package dashboards

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/grafana/grafana-foundation-sdk/go/dashboard"
)

// link is a Grafana data link.
type link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Grafana replaces ${...} in a data link when it is clicked; everything else in an Explore URL is escaped here.
var placeholder = regexp.MustCompile(`\$\{[^}]+\}`)

// The value a data link was clicked on, and a field of the clicked row, escaped for a URL by Grafana.
const (
	clickedValue = "${__value.raw:percentencode}"
	traceIDField = "${__data.fields.trace_id:percentencode}"
	nodeIDField  = "${__data.fields.id:percentencode}"
)

// logsOfRun opens Explore on Ember's log records of the session in the clicked cell.
func logsOfRun(session string) link {
	expr := fmt.Sprintf(`%s | %s="%s"`, emberStream, labelSession, session)
	return link{Title: "Logs of this run", URL: exploreURL(lokiDS, map[string]any{"expr": expr, "queryType": "range"})}
}

// spansOfRun opens Explore on the spans of the session in the clicked cell, by TraceQL on session.id.
func spansOfRun(session string) link {
	query := fmt.Sprintf(`{ span.session.id = "%s" }`, session)
	return link{Title: "Spans of this run", URL: exploreURL(tempoDS, map[string]any{
		"queryType": "traceql", "query": query, "tableType": "spans", "limit": 20,
	})}
}

// traceOf opens Explore on the trace in the clicked row.
func traceOf() link {
	return link{Title: "Trace", URL: exploreURL(tempoDS, map[string]any{"queryType": "traceql", "query": traceIDField})}
}

func exploreURL(source dashboard.DataSourceRef, query map[string]any) string {
	query["refId"] = "A"
	query["datasource"] = map[string]string{"type": *source.Type, "uid": *source.Uid}
	panes := map[string]any{"a": map[string]any{
		"datasource": *source.Uid,
		"queries":    []any{query},
		"range":      map[string]string{"from": "${__from}", "to": "${__to}"},
	}}
	data, err := json.Marshal(panes)
	if err != nil {
		// Only strings, numbers and maps and slices of them are encoded, which cannot fail.
		panic(fmt.Sprintf("encode explore panes: %v", err))
	}
	return "/explore?schemaVersion=1&panes=" + escapeAround(string(data))
}

// escapeAround query-escapes s except its Grafana placeholders.
func escapeAround(s string) string {
	var b strings.Builder
	last := 0
	for _, loc := range placeholder.FindAllStringIndex(s, -1) {
		b.WriteString(url.QueryEscape(s[last:loc[0]]))
		b.WriteString(s[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(url.QueryEscape(s[last:]))
	return b.String()
}
