package newapi

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCover(t *testing.T) {
	gate := func(id string, enabled bool) Instance {
		return Instance{ID: id, Name: id, Plugin: GatePlugin, Enabled: enabled}
	}
	other := Instance{ID: "meter", Name: "meter", Plugin: "vertex-meter", Enabled: true, Global: true}
	global := gate("g", true)
	global.Global = true
	grouped := gate("g", true)
	grouped.Groups = []string{"team-a"}
	modelled := gate("g", true)
	modelled.Models = []string{"gpt-lab"}
	scopedAll := gate("s", true)
	scopedAll.PluginScope = json.RawMessage(`{"models":[],"channel_types":[]}`)
	scopedSome := gate("s", true)
	scopedSome.PluginScope = json.RawMessage(`{"models":["gpt-lab"],"channel_types":[]}`)
	scopedAllWithModels := scopedAll
	scopedAllWithModels.Models = []string{"gpt-lab"}

	cases := []struct {
		name      string
		instances []Instance
		bound     []string
		want      Coverage
	}{
		{"no gate instance", []Instance{other}, nil, Coverage{State: "missing", Note: "New API 里还没有额度闸门实例"}},
		{"bound", []Instance{other, gate("g", true)}, []string{"meter", "g"}, Coverage{State: "bound"}},
		{"not bound", []Instance{gate("g", true)}, []string{"meter"}, Coverage{State: "unbound", Bind: "g"}},
		{"no setting", []Instance{gate("g", true)}, nil, Coverage{State: "unbound", Bind: "g"}},
		{"global", []Instance{global}, nil, Coverage{State: "global"}},
		{"plugin scope covering everything", []Instance{scopedAll}, nil, Coverage{State: "global"}},
		{"plugin scope covering some models", []Instance{scopedSome}, nil, Coverage{State: "partial", Note: "闸门只管部分模型"}},
		{"plugin scope covering everything, models of its own", []Instance{scopedAllWithModels}, nil, Coverage{State: "global"}},
		{"bound with a models filter", []Instance{modelled}, []string{"g"}, Coverage{State: "partial", Note: "闸门只管部分模型"}},
		{"a group's instance only", []Instance{grouped}, nil, Coverage{State: "partial", Note: "闸门只管分组 team-a", Bind: "g"}},
		{"a group's instance bound too", []Instance{grouped}, []string{"g"}, Coverage{State: "bound"}},
		{"bound but disabled", []Instance{gate("g", false)}, []string{"g"}, Coverage{State: "off", Note: "绑的闸门实例「g」已停用"}},
		{"bound but disabled, another enabled", []Instance{gate("g", false), gate("h", true)}, []string{"g"},
			Coverage{State: "off", Note: "绑的闸门实例「g」已停用", Bind: "h"}},
		{"only disabled ones", []Instance{gate("g", false)}, nil, Coverage{State: "unbound", Note: "先在 New API 启用额度闸门实例"}},
		{"the first enabled one is bound", []Instance{gate("g", false), gate("h", true), gate("i", true)}, nil, Coverage{State: "unbound", Bind: "h"}},
	}
	for _, c := range cases {
		if got := Cover(c.instances, c.bound); got != c.want {
			t.Errorf("%s: Cover = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestWithGate(t *testing.T) {
	cases := []struct {
		name, setting, want string
		changed             bool
	}{
		{"empty", "", `{"request_plugins":["g"]}`, true},
		{"null", "null", `{"request_plugins":["g"]}`, true},
		{"other fields kept", `{"proxy":"http://a<b>&c","force_format":true,"request_plugins":["m"]}`,
			`{"force_format":true,"proxy":"http://a<b>&c","request_plugins":["g","m"]}`, true},
		{"bound already", `{"request_plugins":["m","g"]}`, `{"request_plugins":["m","g"]}`, false},
		{"numbers as written", `{"http2_connection_shards":4,"x":1.50}`, `{"http2_connection_shards":4,"request_plugins":["g"],"x":1.50}`, true},
	}
	for _, c := range cases {
		got, changed, err := WithGate(c.setting, "g")
		if err != nil || got != c.want || changed != c.changed {
			t.Errorf("%s: WithGate = %q, %v, %v; want %q, %v", c.name, got, changed, err, c.want, c.changed)
		}
	}
	if _, _, err := WithGate(`["not an object"]`, "g"); err == nil {
		t.Error("WithGate accepted a setting that is not an object")
	}
	if _, _, err := WithGate(`{"request_plugins":"g"}`, "g"); err == nil {
		t.Error("WithGate accepted request_plugins that is not a list")
	}
}

func TestBound(t *testing.T) {
	got, err := Bound(`{"proxy":"","request_plugins":["a","b"]}`)
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("Bound = %v, %v", got, err)
	}
	if got, err := Bound(""); err != nil || got != nil {
		t.Errorf("Bound of an empty setting = %v, %v", got, err)
	}
}
