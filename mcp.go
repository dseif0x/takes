package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"
)

// publicOnly refuses connections to anything but public addresses, checked
// on the address actually dialled (so a name that resolves inwards, or a
// redirect, does not get through): the fetcher must not become a way to
// read services next to this one.
var publicOnly = &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
	DialContext: (&net.Dialer{Timeout: 15 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil || !isPublic(ip) {
			return fmt.Errorf("%s is not a public address", host)
		}
		return nil
	}}).DialContext,
}}

func isPublic(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64 { // 100.64/10, carrier-grade NAT
		return false
	}
	return true
}

// fetchPublic opens a file on the public internet and returns its name.
func fetchPublic(raw string) (string, io.ReadCloser, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, fmt.Errorf("the url must be an http(s) address")
	}
	req, _ := http.NewRequestWithContext(context.Background(), "GET", u.String(), nil)
	req.Header.Set("User-Agent", "takes")
	resp, err := publicOnly.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("fetching the file: %w", err)
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return "", nil, fmt.Errorf("fetching the file: %s", resp.Status)
	}
	return path.Base(resp.Request.URL.Path), resp.Body, nil
}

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

var quietSchema = map[string]any{"type": "boolean", "description": "true = nobody speaks: voices are left out and the prompt says there is no dialogue, only the sounds of the place"}

var tools = []tool{
	{Name: "list_cast", Description: "List the characters, outfits and voices with their ids and descriptions, and the settings presets.",
		InputSchema: obj(map[string]any{}),
		call: func(a *App, _ json.RawMessage) (any, error) {
			items, err := a.Store.Items("")
			if err != nil {
				return nil, err
			}
			type short struct {
				ID          int64   `json:"id"`
				Kind        string  `json:"kind"`
				Name        string  `json:"name"`
				Description string  `json:"description"`
				References  []int64 `json:"references"`
			}
			out := []short{}
			for _, it := range items {
				refs := []int64{}
				for _, as := range it.Assets {
					refs = append(refs, as.ID)
				}
				out = append(out, short{it.ID, it.Kind, it.Name, it.Description, refs})
			}
			presets, err := a.Store.Presets()
			return map[string]any{"items": out, "presets": presets}, err
		}},
	{Name: "save_cast_item", Description: "Create a character, outfit or voice, or change the name/description of an existing one (pass its id). Add its reference files with add_reference afterwards.",
		InputSchema: obj(map[string]any{
			"id":          map[string]any{"type": "integer", "description": "id of an existing item to change; leave out to create"},
			"kind":        map[string]any{"type": "string", "enum": []string{"character", "outfit", "voice"}, "description": "needed when creating"},
			"name":        map[string]any{"type": "string"},
			"description": map[string]any{"type": "string", "description": "a few words the prompt should carry, e.g. looks for a character, material for an outfit"},
		}, "name"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var it Item
			if err := json.Unmarshal(args, &it); err != nil {
				return nil, err
			}
			it.Name = strings.TrimSpace(it.Name)
			if it.Name == "" {
				return nil, fmt.Errorf("a name is needed")
			}
			if it.ID == 0 && it.Kind != "character" && it.Kind != "outfit" && it.Kind != "voice" {
				return nil, fmt.Errorf("kind must be character, outfit or voice")
			}
			id, err := a.Store.SaveItem(it)
			return map[string]int64{"id": id}, err
		}},
	{Name: "add_reference", Description: "Add a reference file to a character or outfit (picture: png, jpg, webp) or to a voice (audio: wav, mp3, flac, ogg, m4a). Give a public http(s) url to fetch it from, or the file itself as base64 in data together with filename.",
		InputSchema: obj(map[string]any{
			"item":     map[string]any{"type": "integer", "description": "id of the character, outfit or voice"},
			"url":      map[string]any{"type": "string", "description": "where to fetch the file (public internet only)"},
			"data":     map[string]any{"type": "string", "description": "the file, base64-encoded (instead of url)"},
			"filename": map[string]any{"type": "string", "description": "file name with its extension; needed with data, optional with url"},
		}, "item"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var p struct {
				Item                int64
				URL, Data, Filename string
			}
			if err := json.Unmarshal(args, &p); err != nil {
				return nil, err
			}
			it, err := a.Store.Item(p.Item)
			if err != nil {
				return nil, err
			}
			var as *Asset
			switch {
			case p.Data != "":
				raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(p.Data))
				if err != nil {
					return nil, fmt.Errorf("data is not valid base64")
				}
				as, err = a.AddReference(it, p.Filename, bytes.NewReader(raw))
				if err != nil {
					return nil, err
				}
			case p.URL != "":
				name, body, err := fetchPublic(p.URL)
				if err != nil {
					return nil, err
				}
				defer body.Close()
				if p.Filename != "" {
					name = p.Filename
				}
				if as, err = a.AddReference(it, name, body); err != nil {
					return nil, err
				}
			default:
				return nil, fmt.Errorf("give a url, or data with a filename")
			}
			return map[string]any{"reference": as.ID, "media": as.Media}, nil
		}},
	{Name: "remove_cast", Description: "Delete a reference file (reference id from list_cast) or a whole character, outfit or voice with its files (item id). Takes already made stay.",
		InputSchema: obj(map[string]any{"item": map[string]any{"type": "integer"}, "reference": map[string]any{"type": "integer"}}),
		call: func(a *App, args json.RawMessage) (any, error) {
			var p struct{ Item, Reference int64 }
			if err := json.Unmarshal(args, &p); err != nil {
				return nil, err
			}
			var files []string
			var err error
			switch {
			case p.Reference != 0:
				files, err = a.Store.DeleteAsset(p.Reference)
			case p.Item != 0:
				files, err = a.Store.DeleteItem(p.Item)
			default:
				return nil, fmt.Errorf("give an item or a reference id")
			}
			a.removeRefs(files)
			return map[string]bool{"ok": err == nil}, err
		}},
	{Name: "retry_take", Description: "Put a failed take back in the queue with everything as it was.",
		InputSchema: obj(map[string]any{"id": map[string]any{"type": "integer"}}, "id"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var p struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(args, &p); err != nil {
				return nil, err
			}
			err := a.Retry(p.ID)
			return map[string]bool{"ok": err == nil}, err
		}},
	{Name: "rework_take", Description: "Queue a reworked copy of a finished take: upscale (bigger, scale 1.5 or 2; re-makes the take with the same seed and adds a detail pass, so small details can shift; only from an original take), smooth (twice the frames, 48 fps), grade (a little more contrast and sharpness). The copy is a new take that remembers the original.",
		InputSchema: obj(map[string]any{"id": map[string]any{"type": "integer"}, "upscale": map[string]any{"type": "boolean"}, "scale": map[string]any{"type": "number", "description": "1.5 (default) or 2"}, "smooth": map[string]any{"type": "boolean"}, "grade": map[string]any{"type": "boolean"}}, "id"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var p struct {
				ID int64
				Post
			}
			if err := json.Unmarshal(args, &p); err != nil {
				return nil, err
			}
			t, err := a.PostProcess(p.ID, p.Post)
			if err != nil {
				return nil, err
			}
			return map[string]int64{"queued": t.ID}, nil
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
		InputSchema: obj(map[string]any{"scene": map[string]any{"type": "string"}, "cast": castSchema, "quiet": quietSchema}, "scene"),
		call: func(a *App, args json.RawMessage) (any, error) {
			var o Order
			if err := json.Unmarshal(args, &o); err != nil {
				return nil, err
			}
			b, err := BuildPrompt(o.Scene, o.Cast, o.Quiet, a.Store.Item)
			if err != nil {
				return nil, err
			}
			return map[string]string{"prompt": b.Prompt}, nil
		}},
	{Name: "queue_takes", Description: "Queue takes of a scene. The cast is put in front of the scene text with its reference pictures and voices. Each take takes minutes; check back with list_takes.",
		InputSchema: obj(map[string]any{
			"scene":   map[string]any{"type": "string", "description": "What happens, second by second: place, camera, actions, spoken lines, sounds"},
			"cast":    castSchema,
			"quiet":   quietSchema,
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 96<<20)).Decode(&req); err != nil {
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
