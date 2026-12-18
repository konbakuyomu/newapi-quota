package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"

	"github.com/konbakuyomu/newapi-quota/internal/ledger"
	"github.com/konbakuyomu/newapi-quota/internal/newapi"
)

// The quota gate only stops what it sees: a channel in a category needs the gate plugin's instance in
// New API, bound to it or global. These two handlers show that per channel and bind the instance.
// They ask New API with the visitor's own dashboard credential, never the service's token, so the page
// shows and changes only what the visitor's role in New API may see and change, and New API records
// the change as the visitor's.

// gates answers, for each channel in a category, whether every request on it goes through the gate.
func (s *Server) gates(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	ctx, auth := r.Context(), r.Header.Get("Authorization")
	view, err := s.Ledger.Overview(ctx, 0)
	if err != nil {
		return err
	}
	instances, err := s.API.Instances(ctx, auth)
	var refused *newapi.Refused
	if errors.As(err, &refused) && refused.Status != http.StatusUnauthorized {
		reply(w, http.StatusOK, map[string]any{"channels": map[string]any{}, "unknown": "New API 没有给出请求插件：" + refused.Error()})
		return nil
	}
	if err != nil {
		fromNewAPI(w, err)
		return nil
	}
	out := map[string]newapi.Coverage{}
	for _, c := range view.Categories {
		for _, id := range c.Channels {
			cover, err := s.coverage(ctx, auth, instances, id)
			if err != nil {
				fromNewAPI(w, err)
				return nil
			}
			out[strconv.Itoa(id)] = cover
		}
	}
	reply(w, http.StatusOK, map[string]any{"channels": out})
	return nil
}

// coverage reads one channel's setting. A channel New API will not show, or whose setting it cannot
// read, is "unknown" with the reason; err is only for New API being unreachable or the visitor's
// sign-in having ended.
func (s *Server) coverage(ctx context.Context, auth string, instances []newapi.Instance, id int) (newapi.Coverage, error) {
	setting, err := s.API.ChannelSetting(ctx, auth, id)
	var refused *newapi.Refused
	if errors.As(err, &refused) && refused.Status != http.StatusUnauthorized {
		return newapi.Coverage{State: "unknown", Note: "New API 回答：" + refused.Error()}, nil
	}
	if err != nil {
		return newapi.Coverage{}, err
	}
	bound, err := newapi.Bound(setting)
	if err != nil {
		return newapi.Coverage{State: "unknown", Note: "渠道设置不是有效的 JSON"}, nil
	}
	return newapi.Cover(instances, bound), nil
}

// bindGate binds the gate's instance to one channel of a category, first among the plugins it binds,
// and keeps every other field of the channel's setting.
func (s *Server) bindGate(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	ctx, auth := r.Context(), r.Header.Get("Authorization")
	id, _ := strconv.Atoi(r.PathValue("id"))
	view, err := s.Ledger.Overview(ctx, 0)
	if err != nil {
		return err
	}
	inCategory := false
	for _, c := range view.Categories {
		inCategory = inCategory || slices.Contains(c.Channels, id)
	}
	if !inCategory {
		return ledger.Invalid("渠道 #" + strconv.Itoa(id) + " 不在任何分类里，用不着闸门")
	}
	instances, err := s.API.Instances(ctx, auth)
	if err != nil {
		fromNewAPI(w, err)
		return nil
	}
	setting, err := s.API.ChannelSetting(ctx, auth, id)
	if err != nil {
		fromNewAPI(w, err)
		return nil
	}
	bound, err := newapi.Bound(setting)
	if err != nil {
		return ledger.Invalid("渠道 #" + strconv.Itoa(id) + " 的设置不是有效的 JSON，请先在 New API 里检查这个渠道")
	}
	cover := newapi.Cover(instances, bound)
	if cover.Covered() {
		reply(w, http.StatusOK, map[string]any{"coverage": cover, "changed": false})
		return nil
	}
	if cover.Bind == "" {
		return ledger.Invalid(cover.Note + "：请在 New API 的「请求插件」里处理")
	}
	next, _, err := newapi.WithGate(setting, cover.Bind)
	if err != nil {
		return ledger.Invalid("渠道 #" + strconv.Itoa(id) + " 的设置读不懂：" + err.Error())
	}
	if err := s.API.SetChannelSetting(ctx, auth, id, next); err != nil {
		fromNewAPI(w, err)
		return nil
	}
	log.Printf("admin %d (%s) bound gate instance %s to channel %d", who.ID, who.Username, cover.Bind, id)
	// Read it back: what counts is what New API kept.
	after, err := s.coverage(ctx, auth, instances, id)
	if err != nil {
		fromNewAPI(w, err)
		return nil
	}
	reply(w, http.StatusOK, map[string]any{"coverage": after, "changed": true})
	return nil
}

// fromNewAPI answers for a call to New API, made as the visitor, that did not succeed.
func fromNewAPI(w http.ResponseWriter, err error) {
	var refused *newapi.Refused
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusUnauthorized:
		reply(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
	case errors.As(err, &refused):
		reply(w, http.StatusForbidden, map[string]any{"error": "New API 没有照做：" + refused.Error()})
	default:
		log.Printf("new api: %v", err)
		reply(w, http.StatusBadGateway, map[string]any{"error": "暂时连不上 New API"})
	}
}
