package provider

import (
	"reflect"
	"testing"
)

func TestCommunityCommands(t *testing.T) {
	both := map[string]bool{"ro": true, "rw": true}
	for name, c := range map[string]struct {
		cur, want map[string]string
		managed   map[string]bool
		cmds      []string
	}{
		"nothing to do": {map[string]string{"a": "ro"}, map[string]string{"a": "ro"}, both, nil},
		"none wanted":   {map[string]string{"a": "ro", "b": "rw"}, nil, both, []string{"no snmp-server community a", "no snmp-server community b"}},
		"swap access":   {map[string]string{"a": "ro", "b": "rw"}, map[string]string{"a": "rw", "b": "ro"}, both, []string{"snmp-server community a rw", "snmp-server community b ro"}},
		"remove first":  {map[string]string{"z": "ro"}, map[string]string{"a": "ro"}, both, []string{"no snmp-server community z", "snmp-server community a ro"}},
		"rw left alone": {map[string]string{"a": "ro", "b": "rw"}, nil, map[string]bool{"ro": true}, []string{"no snmp-server community a"}},
		"rw taken over": {map[string]string{"b": "rw"}, map[string]string{"b": "ro"}, map[string]bool{"ro": true}, []string{"snmp-server community b ro"}},
	} {
		got := communityCommands(c.cur, c.want, c.managed)
		if len(got) == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, c.cmds) {
			t.Errorf("%s: %q, want %q", name, got, c.cmds)
		}
	}
}
