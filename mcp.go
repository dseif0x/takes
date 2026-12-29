package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// A minimal MCP server (streamable HTTP, JSON answers, no sessions): the
// tools give an assistant what the web page gives a person.

type rpcReq struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	call        func(a *App, args json.RawMessage) (any, error)
}

func obj(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required}
}

var castSchema = map[string]any{"type": "array", "description": "The people in the scene", "items": obj(map[string]any{
	"character": map[string]any{"type": "integer", "description": "character id"},
	"outfit":    map[string]any{"type": "integer", "description": "outfit id (optional)"},
	"voice":     map[string]any{"type": "integer", "description": "voice id (optional)"},
}, "character")}

var tools = []tool{
	{Name: "list_cast", Description: "List the characters, outfits and voices with their ids and descriptions, and the settings presets.",
		InputSchema: obj(map[string]any{}),
		call: func(a *App, _ json.RawMessage) (any, error) {
			items, err := a.Store.Items("")
			if err != nil {
				return nil, err
			}
			type short struct {
				ID          int64  `json:"id"`
				Kind        string `json:"kind"`
				Name        string `json:"name"`
				Description string `json:"description"`
				References  int    `json:"references"`
			}
			out := []short{}
			for _, it := range items {
				out = append(out, short{it.ID, it.Kind, it.Name, it.Description, len(it.Assets)})
			}
			presets, err := a.Store.Presets()
			return map[string]any{"items": out, "presets": presets}, err
		}},
	{Name: "get_playbook", Description: "Read the playbook: what has been learned about prompts and settings. Read it before writing a scene.",
		InputSchema: obj(map[string]any{}),
		call:        func(a *App, _ json.RawMessage) (any, error) { return a.Store.Notes(true) }},
	{Name: "add_playbook_note", Description: "Add a finding to the playbook.",
		InputSchema: obj(map[string]any{"title": map[string]any{"type": "string"}, "body": map[string]any{"type": "string"}, "tags": map[string]any{"type": "string"}}, "title", "body"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var n Note
			if err := json.Unmarshal(args, &n); err != nil {
				return nil, err
			}
			n.ID, n.Enabled = 0, true
			id, err := a.Store.SaveNote(n)
			return map[string]int64{"id": id}, err
		}},
	{Name: "preview_prompt", Description: "Show the full prompt a scene and cast would produce, without queueing anything.",
		InputSchema: obj(map[string]any{"scene": map[string]any{"type": "string"}, "cast": castSchema}, "scene"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var o Order
			if err := json.Unmarshal(args, &o); err != nil {
				return nil, err
			}
			b, err := BuildPrompt(o.Scene, o.Cast, a.Store.Item)
			if err != nil {
				return nil, err
			}
			return map[string]string{"prompt": b.Prompt}, nil
		}},
	{Name: "queue_takes", Description: "Queue takes of a scene. The cast is put in front of the scene text with its reference pictures and voices. Each take takes minutes; check back with list_takes.",
		InputSchema: obj(map[string]any{
			"scene":   map[string]any{"type": "string", "description": "What happens, second by second: place, camera, actions, spoken lines, sounds"},
			"cast":    castSchema,
			"preset":  map[string]any{"type": "integer", "description": "settings preset id (default: the first)"},
			"count":   map[string]any{"type": "integer", "description": "number of takes with different seeds (default 1)"},
			"seed":    map[string]any{"type": "integer", "description": "fixed seed (default: random)"},
			"compare": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "more preset ids to run on the same seeds, for an A/B test"},
		}, "scene"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var o Order
			if err := json.Unmarshal(args, &o); err != nil {
				return nil, err
			}
			o.Settings, o.Parent = nil, 0
			takes, err := a.Order(o)
			if err != nil {
				return nil, err
			}
			ids := []int64{}
			for _, t := range takes {
				ids = append(ids, t.ID)
			}
			return map[string]any{"queued": ids}, nil
		}},
	{Name: "list_takes", Description: "List takes, newest first. Filter by status (queued, running, done, failed), search words, a character/outfit/voice id, or minimum rating (1 = keepers).",
		InputSchema: obj(map[string]any{"status": map[string]any{"type": "string"}, "query": map[string]any{"type": "string"}, "item": map[string]any{"type": "integer"},
			"min_rating": map[string]any{"type": "integer"}, "limit": map[string]any{"type": "integer"}}),
		call: func(a *App, args json.RawMessage) (any, error) {
			var p struct {
				Status, Query string
				Item          int64
				MinRating     *int `json:"min_rating"`
				Limit         int
			}
			if err := json.Unmarshal(args, &p); err != nil {
				return nil, err
			}
			f := TakeFilter{Status: p.Status, Query: p.Query, Item: p.Item, Limit: p.Limit}
			if f.Limit == 0 {
				f.Limit = 20
			}
			if p.MinRating != nil {
				f.MinRating, f.HasRating = *p.MinRating, true
			}
			return a.Store.Takes(f)
		}},
	{Name: "rate_take", Description: "Rate a take (1 keeper, 0 none, -1 rejected) and optionally leave a note on it.",
		InputSchema: obj(map[string]any{"id": map[string]any{"type": "integer"}, "rating": map[string]any{"type": "integer"}, "note": map[string]any{"type": "string"}}, "id", "rating"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var p struct {
				ID     int64
				Rating int
				Note   *string
			}
			if err := json.Unmarshal(args, &p); err != nil {
				return nil, err
			}
			if p.Rating < -1 || p.Rating > 1 {
				return nil, fmt.Errorf("rating is -1, 0 or 1")
			}
			return map[string]bool{"ok": true}, a.Store.Rate(p.ID, p.Rating, p.Note)
		}},
}

func (a *App) handleMCP(w http.ResponseWriter, r *http.Request) {
	if a.Token != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(a.Token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	var req rpcReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.ID == nil { // a notification: nothing to answer
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		reply["result"] = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo":   map[string]string{"name": "takes", "version": "1"},
			"instructions": "takes makes short videos of recurring characters with MiniMax H3. Read get_playbook and list_cast first, then queue_takes and review the results with list_takes."}
	case "ping":
		reply["result"] = map[string]any{}
	case "tools/list":
		reply["result"] = map[string]any{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		json.Unmarshal(req.Params, &p)
		if len(p.Arguments) == 0 {
			p.Arguments = json.RawMessage("{}")
		}
		reply["error"] = map[string]any{"code": -32602, "message": "unknown tool " + p.Name}
		for _, t := range tools {
			if t.Name != p.Name {
				continue
			}
			delete(reply, "error")
			out, err := t.call(a, p.Arguments)
			text, isErr := "", false
			if err != nil {
				text, isErr = err.Error(), true
			} else {
				b, _ := json.Marshal(out)
				text = string(b)
			}
			reply["result"] = map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": isErr}
		}
	default:
		reply["error"] = map[string]any{"code": -32601, "message": "method not found"}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(reply)
}
