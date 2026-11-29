package config

import (
	"strings"
	"testing"
)

func TestRewriteStoreMarkerForms(t *testing.T) {
	const newID = "11111111-2222-4333-8444-555555555555"
	const old = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	cases := map[string][2]string{
		"block":        {"a: 1\nconfig_store:\n  id: " + old + "\nb: 2\n", "a: 1\nconfig_store:\n  id: " + newID + "\nb: 2\n"},
		"quoted":       {"config_store:\n  id: \"" + old + "\"\n", "config_store:\n  id: \"" + newID + "\"\n"},
		"flow":         {"config_store: {id: " + old + "} # c\nb: 2\n", "config_store: {id: " + newID + "} # c\nb: 2\n"},
		"crlf":         {"config_store:\r\n  id: " + old + "\r\nb: 2\r\n", "config_store:\r\n  id: " + newID + "\r\nb: 2\r\n"},
		"empty marker": {"config_store:\nb: 2\n", "config_store:\n  id: " + newID + "\nb: 2\n"},
		"null marker":  {"config_store: ~\nb: 2\n", "config_store: {id: " + newID + "}\nb: 2\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := RewriteStoreMarker([]byte(c[0]), newID)
			if err != nil || string(got) != c[1] {
				t.Fatalf("got %q, err %v\nwant %q", got, err, c[1])
			}
		})
	}
	if _, err := RewriteStoreMarker([]byte("a: 1\n"), newID); err == nil {
		t.Fatal("a document without the marker must be refused")
	}
}

func TestMaskEntryYAML(t *testing.T) {
	in := "url: https://x.test\ntoken: abc\ntoken_env: MY_TOKEN\nauth:\n  secret: s1\n  user: u\nlist:\n  - api_key: k1\n"
	got := MaskEntryYAML(in)
	for _, leak := range []string{"abc", "s1", "k1"} {
		if strings.Contains(got, leak) {
			t.Fatalf("%q leaked:\n%s", leak, got)
		}
	}
	for _, keep := range []string{"https://x.test", "MY_TOKEN"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("%q must stay:\n%s", keep, got)
		}
	}
	if strings.Contains(MaskEntryYAML("env:\n  KEY: value\n"), "value") {
		t.Fatal("env values are masked")
	}
}
