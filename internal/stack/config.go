package stack

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"text/template"
)

//go:embed conf
var templates embed.FS

// rendered maps each template in conf/ to the file it becomes under Stack.Dir/conf.
func rendered() map[string][]string {
	return map[string][]string{
		"prometheus.yml":   {"prometheus.yml"},
		"tempo.yaml":       {"tempo.yaml"},
		"loki.yaml":        {"loki.yaml"},
		"grafana.ini":      {"grafana.ini"},
		"datasources.yaml": {"provisioning", "datasources", "ember.yaml"},
		"dashboards.yaml":  {"provisioning", "dashboards", "ember.yaml"},
	}
}

// templateData is what the templates see: the ports and the paths under Stack.Dir.
type templateData struct {
	Ports Ports
	s     Stack
}

func (d templateData) Data(elem ...string) string { return d.s.data(elem...) }

func (d templateData) Conf(elem ...string) string { return d.s.conf(elem...) }

// writeConfigs renders the programs' configs and Grafana's provisioning into Stack.Dir/conf, replacing what an
// earlier start wrote, and copies the dashboards (the *.json in dashboards) there for Grafana to provision.
func (s Stack) writeConfigs(dashboards fs.FS) error {
	if err := os.RemoveAll(s.conf()); err != nil {
		return fmt.Errorf("clear %s: %w", s.conf(), err)
	}
	funcs := template.FuncMap{"quote": strconv.Quote}
	for name, target := range rendered() {
		tmpl, err := template.New(name).Funcs(funcs).Option("missingkey=error").ParseFS(templates, path.Join("conf", name))
		if err != nil {
			return fmt.Errorf("parse the %s template: %w", name, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, templateData{Ports: s.Ports, s: s}); err != nil {
			return fmt.Errorf("render %s: %w", name, err)
		}
		if err := writeFile(s.conf(target...), buf.Bytes()); err != nil {
			return err
		}
	}
	files, err := fs.Glob(dashboards, "*.json")
	if err != nil {
		return fmt.Errorf("find the dashboards to provision: %w", err)
	}
	if len(files) == 0 {
		return errors.New("this build has no dashboards to provision")
	}
	for _, name := range files {
		data, err := fs.ReadFile(dashboards, name)
		if err != nil {
			return fmt.Errorf("read dashboard %s: %w", name, err)
		}
		if err := writeFile(s.conf("dashboards", name), data); err != nil {
			return err
		}
	}
	for _, p := range s.Parts {
		if err := os.MkdirAll(s.data(p.Name), 0o700); err != nil {
			return fmt.Errorf("create %s: %w", s.data(p.Name), err)
		}
	}
	return nil
}

func writeFile(name string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return fmt.Errorf("create the directory of %s: %w", name, err)
	}
	if err := os.WriteFile(name, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
