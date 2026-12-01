package setup

import (
	"maps"
	"strings"
	"testing"
)

func TestSetJSONKeyKeepsOrderAndOtherValues(t *testing.T) {
	in := `{"zeta": 1, "env": {"KEEP": "x", "LIST": "a,b"}, "alpha": [1, {"n": null}], "a&b": "<tag>"}`
	out, err := setJSONKey([]byte(in), "env.NEW", "v", false)
	if err != nil {
		t.Fatal(err)
	}
	if out, err = setJSONKey(out, "env.LIST", "c", true); err != nil {
		t.Fatal(err)
	}
	if out, err = setJSONKey(out, "env.LIST", "a", true); err != nil {
		t.Fatal(err)
	}
	want := `{
  "zeta": 1,
  "env": {
    "KEEP": "x",
    "LIST": "a,b,c",
    "NEW": "v"
  },
  "alpha": [
    1,
    {
      "n": null
    }
  ],
  "a&b": "<tag>"
}
`
	if string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if got, _ := jsonValue(out, "env.NEW"); got != "v" {
		t.Errorf("jsonValue(env.NEW) = %q", got)
	}
	if got, _ := jsonValue(out, "missing.key"); got != "" {
		t.Errorf("jsonValue(missing.key) = %q", got)
	}
}

func TestSetJSONKeyCreatesFileAndRejectsNonObjects(t *testing.T) {
	out, err := setJSONKey(nil, "env.K", "v", false)
	if err != nil || string(out) != "{\n  \"env\": {\n    \"K\": \"v\"\n  }\n}\n" {
		t.Errorf("new file = %q, %v", out, err)
	}
	if _, err := setJSONKey([]byte(`{"env": "text"}`), "env.K", "v", false); err == nil {
		t.Error("setting a key inside a string succeeded")
	}
	if _, err := setJSONKey([]byte(`[1]`), "K", "v", false); err == nil {
		t.Error("setting a key in an array succeeded")
	}
}

func TestEnvLines(t *testing.T) {
	in := "# comment\nexport A=\"quoted\"\nB=one,two\n"
	if v, ok := envValue([]byte(in), "A"); !ok || v != "quoted" {
		t.Errorf("envValue(A) = %q, %v", v, ok)
	}
	out, err := setEnvLine([]byte(in), "B", "three", true)
	if err != nil {
		t.Fatal(err)
	}
	if out, err = setEnvLine(out, "C", "x y", false); err != nil {
		t.Fatal(err)
	}
	if want := "# comment\nexport A=\"quoted\"\nB=one,two,three\nC=x y\n"; string(out) != want {
		t.Errorf("got %q, want %q", out, want)
	}
	for _, bad := range [][2]string{{"BAD KEY", "v"}, {"K", "line\nbreak"}} {
		if _, err := setEnvLine(nil, bad[0], bad[1], false); err == nil {
			t.Errorf("setEnvLine(%q, %q) succeeded", bad[0], bad[1])
		}
	}
}

func TestShellQuoting(t *testing.T) {
	value := `it's $HOME \n`
	if got := shQuote(value); got != `'it'\''s $HOME \n'` {
		t.Errorf("shQuote = %s", got)
	}
	if got := fishQuote(value); got != `'it\'s $HOME \\n'` {
		t.Errorf("fishQuote = %s", got)
	}
	if got := psQuote(value); got != `'it''s $HOME \n'` {
		t.Errorf("psQuote = %s", got)
	}
	if !strings.HasPrefix(headerVariable("traces", "x-api-key"), "EMBER_EXPORT_TRACES_X_API_KEY") {
		t.Errorf("headerVariable = %s", headerVariable("traces", "x-api-key"))
	}
}

func TestParseEnv(t *testing.T) {
	in := "# comment\r\nA=1\r\nexport B=\"two words\"\nC='x'\nD=a=b\nBAD NAME=x\nE = spaced\nA=last\n\n"
	want := map[string]string{"A": "last", "B": "two words", "C": "x", "D": "a=b"}
	if got := ParseEnv([]byte(in)); !maps.Equal(got, want) {
		t.Errorf("ParseEnv = %v, want %v", got, want)
	}
}
