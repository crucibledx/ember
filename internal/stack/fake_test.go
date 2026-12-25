package stack

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// fakeEnv makes this test binary act as a stack program: the archives TestStackRun serves hold a shell script that
// runs it with fakeEnv set to the script's path. It listens where the program's config says the real one would.
const fakeEnv = "EMBER_STACK_FAKE"

func TestMain(m *testing.M) {
	if program := os.Getenv(fakeEnv); program != "" {
		os.Exit(fakeProgram(program, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeProgram exits at once when a file named like the program plus ".exit" exists, as a program given a bad flag.
func fakeProgram(program string, args []string) int {
	go func() { // a test that fails before stopping it leaves nothing running for long
		time.Sleep(time.Minute)
		os.Exit(3)
	}()
	if _, err := os.Stat(program + ".exit"); err == nil {
		fmt.Println("fake: told to exit")
		return 2
	}
	name := filepath.Base(program)
	addrs, err := fakeAddrs(strings.TrimSuffix(name, "-os-arch"), args)
	if err != nil {
		fmt.Println("fake:", err)
		return 2
	}
	for _, addr := range addrs {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			fmt.Println("fake:", err)
			return 2
		}
		fmt.Println("fake", name, "listening on", l.Addr())
		go func() { _ = http.Serve(l, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})) }()
	}
	select {}
}

// fakeAddrs reads the addresses the real program would listen on from its flags and config.
func fakeAddrs(name string, args []string) ([]string, error) {
	flag := func(prefix string) string {
		for i, a := range args {
			if v, ok := strings.CutPrefix(a, prefix+"="); ok {
				return v
			}
			if a == prefix && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	switch name {
	case "prometheus":
		return []string{flag("--web.listen-address")}, nil
	case "grafana":
		return fakeINIAddr(flag("--config"))
	}
	var conf struct {
		Server struct {
			HTTPAddr string `yaml:"http_listen_address"`
			HTTPPort int    `yaml:"http_listen_port"`
			GRPCAddr string `yaml:"grpc_listen_address"`
			GRPCPort int    `yaml:"grpc_listen_port"`
		}
		Distributor struct {
			Receivers struct {
				OTLP struct {
					Protocols struct {
						GRPC struct{ Endpoint string }
					}
				}
			}
		}
		Memberlist struct {
			BindAddr []string `yaml:"bind_addr"`
			BindPort int      `yaml:"bind_port"`
		}
	}
	data, err := os.ReadFile(flag("-config.file"))
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(data, &conf); err != nil {
		return nil, err
	}
	s := conf.Server
	addrs := []string{fmt.Sprintf("%s:%d", s.HTTPAddr, s.HTTPPort), fmt.Sprintf("%s:%d", s.GRPCAddr, s.GRPCPort)}
	if name == "tempo" {
		addrs = append(addrs, conf.Distributor.Receivers.OTLP.Protocols.GRPC.Endpoint,
			fmt.Sprintf("%s:%d", strings.Join(conf.Memberlist.BindAddr, ","), conf.Memberlist.BindPort))
	}
	return addrs, nil
}

func fakeINIAddr(path string) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec // the config the test's stack wrote
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var section, addr, port string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		switch key, value = strings.TrimSpace(key), strings.TrimSpace(value); {
		case section == "[server]" && key == "http_addr":
			addr = value
		case section == "[server]" && key == "http_port":
			port = value
		}
	}
	return []string{addr + ":" + port}, sc.Err()
}
