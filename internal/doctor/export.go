package doctor

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/tree"
)

// export connects to every distinct endpoint a signal is exported to: its own, else the shared one.
func (d *doctor) export(ctx context.Context, cfg config.Config) Check {
	e := cfg.Export
	caFile, _ := config.Expand(e.TLS.CAFile, d.lookup)
	var reached, failed []string
	seen := map[string]bool{}
	for _, signal := range []string{"traces", "metrics", "logs"} {
		raw := e.For(signal).Endpoint
		endpoint, _ := config.Expand(raw, d.lookup) // Validate passed, so it expands
		if endpoint == "" || seen[endpoint] {
			continue
		}
		seen[endpoint] = true
		shown := shownURL(endpoint)
		if raw != endpoint {
			// As config validation does: an expanded value may hold a secret, so name the reference instead.
			shown = fmt.Sprintf("%q (expanded)", raw)
		}
		if err := d.network.Reach(ctx, endpoint, caFile); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%v)", shown, err))
			continue
		}
		reached = append(reached, shown)
	}
	if len(failed) > 0 {
		return Check{ID: "export", Status: Fail, Message: "cannot reach " + strings.Join(failed, ", "),
			Fix: "check export.endpoint in config.yaml, the network and any proxy; for a certificate error set export.tls.ca_file"}
	}
	return Check{ID: "export", Status: OK, Message: "reachable: " + strings.Join(reached, ", ")}
}

// shownURL drops the parts of a URL that may carry credentials. A value that does not parse as a URL with a host,
// such as user:secret@host (an opaque URL of scheme user), is not shown at all.
func shownURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return "(an endpoint that is not a URL)"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

func contentCheck(cfg config.Config) Check {
	if cfg.Privacy.Content {
		return Check{ID: "content.ember", Status: Warn,
			Message: "privacy.content is true in config.yaml: prompts, tool inputs and results leave the machine",
			Fix:     "set privacy.content: false in config.yaml, rerun ember setup and restart Ember"}
	}
	return Check{ID: "content.ember", Status: OK, Message: "content capture is off in config.yaml"}
}

func (d *doctor) attribution(cfg config.Config) Check {
	files := cfg.Attribution.Files
	if len(files) == 0 {
		return Check{ID: "attribution", Status: OK, Message: "no attribution files configured"}
	}
	var failed, bad []string
	for _, f := range files {
		path, _ := config.Expand(f.Path, d.lookup)
		path = config.HomePath(path, d.req.Env.Home)
		data, err := d.files.ReadFile(path)
		if err == nil {
			var skipped int
			if _, skipped, err = tree.ParseAttribution(bytes.NewReader(data), f.Format); err == nil && skipped > 0 {
				bad = append(bad, fmt.Sprintf("%d in %s", skipped, path))
			}
		}
		if err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) > 0 {
		return Check{ID: "attribution", Status: Fail, Message: "cannot read " + strings.Join(failed, "; "),
			Fix: "fix the path in attribution.files of config.yaml, or make the file readable by this user"}
	}
	if len(bad) > 0 {
		return Check{ID: "attribution", Status: Warn, Message: "bad lines skipped: " + strings.Join(bad, ", "),
			Fix: "fix or remove the lines that are not records of the file's format in attribution.files of config.yaml"}
	}
	return Check{ID: "attribution", Status: OK, Message: fmt.Sprintf("%d attribution files readable", len(files))}
}
