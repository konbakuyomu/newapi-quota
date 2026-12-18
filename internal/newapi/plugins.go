package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// GatePlugin is the key of the quota gate request plugin (plugin/quota_gate.js).
const GatePlugin = "quota-gate"

// Instance is a request plugin instance as New API lists it. The config is never read: New API sends
// it to the root user, and an instance's config can hold the key of another service.
type Instance struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Plugin      string          `json:"plugin"`
	Enabled     bool            `json:"enabled"`
	Global      bool            `json:"global"`
	Groups      []string        `json:"groups"`
	Models      []string        `json:"models"`
	PluginScope json.RawMessage `json:"plugin_scope"`
}

// scoped reports whether the instance follows its plugin's own scope instead of a place set by hand.
func (i Instance) scoped() bool {
	s := strings.TrimSpace(string(i.PluginScope))
	return s != "" && s != "null"
}

// Coverage says whether the quota gate runs for every request on one channel.
type Coverage struct {
	// State is one of
	//   bound    an enabled gate instance is bound to the channel
	//   global   an enabled gate instance runs on every channel
	//   partial  a gate runs only for some models or user groups
	//   off      the gate instance bound to the channel is disabled
	//   unbound  no gate runs on the channel
	//   missing  New API has no gate instance at all
	State string `json:"state"`
	Note  string `json:"note,omitempty"`
	// Bind is the instance a bind would add to the channel; empty when none can be added.
	Bind string `json:"bind,omitempty"`
}

// Covered reports whether every request on the channel goes through the gate.
func (c Coverage) Covered() bool { return c.State == "bound" || c.State == "global" }

// Cover works out the quota gate's coverage of a channel that binds the instance ids in bound, the way
// New API picks the instances that run for a request: plugin-scoped and global ones, those of the
// request's user group, then the channel's own; an instance whose models leave a model out skips it.
func Cover(instances []Instance, bound []string) Coverage {
	var gates []Instance
	for _, i := range instances {
		if i.Plugin == GatePlugin {
			gates = append(gates, i)
		}
	}
	if len(gates) == 0 {
		return Coverage{State: "missing", Note: "New API 里还没有额度闸门实例"}
	}
	bind := ""
	for _, i := range gates {
		if i.Enabled && !i.scoped() && len(i.Models) == 0 {
			bind = i.ID
			break
		}
	}
	for _, i := range gates {
		if !i.Enabled {
			continue
		}
		if i.scoped() { // its own models do not count: New API takes them from the scope
			var scope struct {
				Models       []string `json:"models"`
				ChannelTypes []int    `json:"channel_types"`
			}
			if json.Unmarshal(i.PluginScope, &scope) == nil && len(scope.Models) == 0 && len(scope.ChannelTypes) == 0 {
				return Coverage{State: "global"}
			}
			continue
		}
		if len(i.Models) > 0 {
			continue
		}
		if i.Global {
			return Coverage{State: "global"}
		}
		if slices.Contains(bound, i.ID) {
			return Coverage{State: "bound"}
		}
	}
	for _, i := range gates {
		if !i.Enabled {
			continue
		}
		applies := i.Global || i.scoped() || slices.Contains(bound, i.ID)
		switch {
		case applies:
			return Coverage{State: "partial", Note: "闸门只管部分模型", Bind: bind}
		case len(i.Groups) > 0:
			return Coverage{State: "partial", Note: "闸门只管分组 " + strings.Join(i.Groups, "、"), Bind: bind}
		}
	}
	for _, i := range gates {
		if slices.Contains(bound, i.ID) {
			return Coverage{State: "off", Note: "绑的闸门实例「" + i.Name + "」已停用", Bind: bind}
		}
	}
	if bind == "" {
		return Coverage{State: "unbound", Note: "先在 New API 启用额度闸门实例"}
	}
	return Coverage{State: "unbound", Bind: bind}
}

// Bound reads the instance ids a channel's setting binds, in run order.
func Bound(setting string) ([]string, error) {
	fields, err := settingFields(setting)
	if err != nil {
		return nil, err
	}
	var ids []string
	if raw, ok := fields["request_plugins"]; ok {
		if err := json.Unmarshal(raw, &ids); err != nil {
			return nil, fmt.Errorf("request_plugins of the channel setting: %w", err)
		}
	}
	return ids, nil
}

// WithGate returns setting with instance first among the plugins it binds, so the gate refuses a
// request before another bound plugin works on it. Every other field is kept. changed is false when
// the setting binds the instance already.
func WithGate(setting, instance string) (out string, changed bool, err error) {
	fields, err := settingFields(setting)
	if err != nil {
		return "", false, err
	}
	ids, err := Bound(setting)
	if err != nil {
		return "", false, err
	}
	if slices.Contains(ids, instance) {
		return setting, false, nil
	}
	raw, err := marshal(append([]string{instance}, ids...))
	if err != nil {
		return "", false, err
	}
	fields["request_plugins"] = raw
	encoded, err := marshal(fields)
	if err != nil {
		return "", false, err
	}
	return string(encoded), true, nil
}

func settingFields(setting string) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if s := strings.TrimSpace(setting); s != "" && s != "null" {
		if err := json.Unmarshal([]byte(s), &fields); err != nil {
			return nil, fmt.Errorf("the channel setting is not a JSON object: %w", err)
		}
		if fields == nil { // the setting was the JSON null
			fields = map[string]json.RawMessage{}
		}
	}
	return fields, nil
}

// marshal encodes v without escaping <, > and &, the way the setting was written.
func marshal(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// Refused is New API turning down a call made with the visitor's own sign-in.
type Refused struct {
	Status  int
	Message string
}

func (e *Refused) Error() string {
	if e.Message == "" {
		return "New API answered HTTP " + strconv.Itoa(e.Status)
	}
	return e.Message
}

// asVisitor makes one call with the visitor's dashboard credential and reads data into out.
// The visitor's own permissions in New API decide what is allowed.
func (c *Client) asVisitor(ctx context.Context, method, path, authorization string, body, out any) error {
	status, env, err := c.call(ctx, method, path, authorization, body)
	if err != nil {
		return err
	}
	if status >= 500 {
		return fmt.Errorf("New API answered %d to %s %s", status, method, path)
	}
	if status != http.StatusOK || !env.Success {
		return &Refused{Status: status, Message: env.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("New API's answer to %s %s: %w", method, path, err)
	}
	return nil
}

// Instances lists New API's request plugin instances, as the visitor.
func (c *Client) Instances(ctx context.Context, authorization string) ([]Instance, error) {
	var data struct {
		Instances []Instance `json:"instances"`
	}
	if err := c.asVisitor(ctx, http.MethodGet, "/api/request_plugin/instances", authorization, nil, &data); err != nil {
		return nil, err
	}
	return data.Instances, nil
}

// ChannelSetting reads a channel's setting, a JSON object New API keeps as a string, as the visitor.
// New API leaves the channel's key out of this answer.
func (c *Client) ChannelSetting(ctx context.Context, authorization string, id int) (string, error) {
	var data struct {
		ID      int     `json:"id"`
		Setting *string `json:"setting"`
	}
	if err := c.asVisitor(ctx, http.MethodGet, "/api/channel/"+strconv.Itoa(id), authorization, nil, &data); err != nil {
		return "", err
	}
	if data.ID != id {
		return "", fmt.Errorf("New API answered with channel %d for channel %d", data.ID, id)
	}
	if data.Setting == nil {
		return "", nil
	}
	return *data.Setting, nil
}

// SetChannelSetting replaces a channel's setting and no other field, as the visitor.
func (c *Client) SetChannelSetting(ctx context.Context, authorization string, id int, setting string) error {
	return c.asVisitor(ctx, http.MethodPut, "/api/channel/", authorization, map[string]any{"id": id, "setting": setting}, nil)
}
