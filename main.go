// takes: a small studio in front of ComfyUI for MiniMax H3 reference-to-video.
// Characters, outfits and voices with their reference files, a scene builder,
// a queue of takes, a library that remembers how each clip was made, a
// playbook of what worked, and an MCP endpoint so an assistant can do the same.
package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

//go:embed web
var webFS embed.FS

type App struct {
	Store  *Store
	Comfy  *Comfy
	Worker *Worker
	Data   string
	Token  string // bearer token for /mcp; empty = open
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	data := env("DATA_DIR", "./data")
	media := env("MEDIA_DIR", data)
	for _, d := range []string{data, filepath.Join(media, "refs"), filepath.Join(media, "takes")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Fatal(err)
		}
	}
	store, err := OpenStore(filepath.Join(data, "takes.db"))
	if err != nil {
		log.Fatal(err)
	}
	comfy := &Comfy{
		URL:      strings.TrimRight(env("COMFY_URL", "http://127.0.0.1:8188"), "/"),
		WakeURL:  os.Getenv("COMFY_WAKE_URL"),
		Text:     env("H3_TEXT_ENCODER", "qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors"),
		VAE:      env("H3_VIDEO_VAE", "minimax_h3_video_vae_int8_convrot.safetensors"),
		AudioVAE: env("H3_AUDIO_VAE", "minimax_h3_audio_vae_fp32.safetensors"),
	}
	app := &App{Store: store, Comfy: comfy, Data: media, Token: os.Getenv("MCP_TOKEN")}
	app.Worker = &Worker{Store: store, Comfy: comfy, Data: media}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go app.Worker.Run(ctx)

	srv := &http.Server{Addr: ":" + env("PORT", "8080"), Handler: app.Routes()}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()
	log.Printf("takes listening on %s, ComfyUI at %s", srv.Addr, comfy.URL)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.Handle("GET /media/refs/", http.StripPrefix("/media/refs/", http.FileServer(http.Dir(filepath.Join(a.Data, "refs")))))
	mux.Handle("GET /media/takes/", http.StripPrefix("/media/takes/", http.FileServer(http.Dir(filepath.Join(a.Data, "takes")))))
	mux.HandleFunc("POST /mcp", a.handleMCP)

	api := func(pattern string, h func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			// Browsers cannot add this header across sites without a preflight
			// this server never answers: a guard against cross-site requests.
			if r.Method != "GET" && r.Header.Get("X-Takes") == "" {
				http.Error(w, "missing X-Takes header", http.StatusForbidden)
				return
			}
			out, err := h(r)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				out = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(out)
		})
	}
	id := func(r *http.Request) int64 { n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64); return n }
	ok := map[string]bool{"ok": true}

	api("GET /api/state", func(r *http.Request) (any, error) {
		items, err := a.Store.Items("")
		if err != nil {
			return nil, err
		}
		presets, err := a.Store.Presets()
		if err != nil {
			return nil, err
		}
		counts, err := a.Store.Counts()
		return map[string]any{"items": items, "presets": presets, "counts": counts}, err
	})
	api("GET /api/models", func(r *http.Request) (any, error) {
		if err := a.Comfy.Wake(r.Context()); err != nil {
			return nil, err
		}
		return a.Comfy.Models(r.Context())
	})
	api("POST /api/items", func(r *http.Request) (any, error) {
		var it Item
		if err := json.NewDecoder(r.Body).Decode(&it); err != nil {
			return nil, err
		}
		it.Name = strings.TrimSpace(it.Name)
		if it.Name == "" {
			return nil, fmt.Errorf("a name is needed")
		}
		if it.ID == 0 && it.Kind != "character" && it.Kind != "outfit" && it.Kind != "voice" {
			return nil, fmt.Errorf("kind must be character, outfit or voice")
		}
		n, err := a.Store.SaveItem(it)
		return map[string]int64{"id": n}, err
	})
	api("DELETE /api/items/{id}", func(r *http.Request) (any, error) {
		files, err := a.Store.DeleteItem(id(r))
		a.removeRefs(files)
		return ok, err
	})
	api("POST /api/items/{id}/assets", func(r *http.Request) (any, error) {
		it, err := a.Store.Item(id(r))
		if err != nil {
			return nil, err
		}
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			return nil, err
		}
		want, exts := "image", map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true}
		if it.Kind == "voice" {
			want, exts = "audio", map[string]bool{".wav": true, ".mp3": true, ".flac": true, ".ogg": true, ".m4a": true}
		}
		added := 0
		for _, fh := range r.MultipartForm.File["file"] {
			ext := strings.ToLower(filepath.Ext(fh.Filename))
			if !exts[ext] {
				return nil, fmt.Errorf("%s: a %s needs %s files", fh.Filename, it.Kind, want)
			}
			src, err := fh.Open()
			if err != nil {
				return nil, err
			}
			name := fmt.Sprintf("%s_%d_%s%s", it.Kind, it.ID, randHex(6), ext)
			dst, err := os.Create(filepath.Join(a.Data, "refs", name))
			if err != nil {
				src.Close()
				return nil, err
			}
			_, err = io.Copy(dst, src)
			src.Close()
			if cerr := dst.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return nil, err
			}
			if _, err := a.Store.AddAsset(Asset{ItemID: it.ID, Media: want, File: name}); err != nil {
				return nil, err
			}
			added++
		}
		return map[string]int{"added": added}, nil
	})
	api("DELETE /api/assets/{id}", func(r *http.Request) (any, error) {
		files, err := a.Store.DeleteAsset(id(r))
		a.removeRefs(files)
		return ok, err
	})

	api("POST /api/presets", func(r *http.Request) (any, error) {
		var p Preset
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.Name) == "" {
			return nil, fmt.Errorf("a name is needed")
		}
		if err := p.Settings.Normalize(); err != nil {
			return nil, err
		}
		n, err := a.Store.SavePreset(p)
		return map[string]int64{"id": n}, err
	})
	api("DELETE /api/presets/{id}", func(r *http.Request) (any, error) { return ok, a.Store.DeletePreset(id(r)) })

	api("GET /api/notes", func(r *http.Request) (any, error) { return a.Store.Notes(false) })
	api("POST /api/notes", func(r *http.Request) (any, error) {
		var n Note
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			return nil, err
		}
		if strings.TrimSpace(n.Title) == "" {
			return nil, fmt.Errorf("a title is needed")
		}
		nid, err := a.Store.SaveNote(n)
		return map[string]int64{"id": nid}, err
	})
	api("DELETE /api/notes/{id}", func(r *http.Request) (any, error) { return ok, a.Store.DeleteNote(id(r)) })

	api("POST /api/build", func(r *http.Request) (any, error) {
		var o Order
		if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
			return nil, err
		}
		b, err := BuildPrompt(o.Scene, o.Cast, a.Store.Item)
		if err != nil {
			return nil, err
		}
		return map[string]any{"prompt": b.Prompt, "pictures": countRefs(b.Refs, "image"), "audios": countRefs(b.Refs, "audio")}, nil
	})
	api("POST /api/takes", func(r *http.Request) (any, error) {
		var o Order
		if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
			return nil, err
		}
		return a.Order(o)
	})
	api("GET /api/takes", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		f := TakeFilter{Status: q.Get("status"), Query: q.Get("q"), Compare: q.Get("compare")}
		f.Item, _ = strconv.ParseInt(q.Get("item"), 10, 64)
		f.Limit, _ = strconv.Atoi(q.Get("limit"))
		f.Offset, _ = strconv.Atoi(q.Get("offset"))
		if v := q.Get("rating"); v != "" {
			f.MinRating, _ = strconv.Atoi(v)
			f.HasRating = true
		}
		takes, err := a.Store.Takes(f)
		if err != nil {
			return nil, err
		}
		counts, err := a.Store.Counts()
		return map[string]any{"takes": takes, "counts": counts}, err
	})
	api("GET /api/takes/{id}", func(r *http.Request) (any, error) { return a.Store.Take(id(r)) })
	api("POST /api/takes/{id}/rate", func(r *http.Request) (any, error) {
		var b struct {
			Rating int     `json:"rating"`
			Note   *string `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return nil, err
		}
		if b.Rating < -1 || b.Rating > 1 {
			return nil, fmt.Errorf("rating is -1, 0 or 1")
		}
		return ok, a.Store.Rate(id(r), b.Rating, b.Note)
	})
	api("POST /api/takes/{id}/again", func(r *http.Request) (any, error) {
		var b struct {
			Count int `json:"count"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		return a.Again(id(r), b.Count)
	})
	api("DELETE /api/takes/{id}", func(r *http.Request) (any, error) {
		t, err := a.Store.Take(id(r))
		if err != nil {
			return nil, err
		}
		if t.Status == "running" {
			return nil, fmt.Errorf("this take is being made right now")
		}
		if t.File != "" {
			os.Remove(filepath.Join(a.Data, "takes", filepath.Base(t.File)))
			os.Remove(filepath.Join(a.Data, "takes", stillName(filepath.Base(t.File))))
		}
		return ok, a.Store.DeleteTake(t.ID)
	})
	return mux
}

func (a *App) removeRefs(files []string) {
	for _, f := range files {
		os.Remove(filepath.Join(a.Data, "refs", filepath.Base(f)))
	}
}

func countRefs(refs []Ref, media string) int {
	c := 0
	for _, r := range refs {
		if r.Media == media {
			c++
		}
	}
	return c
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func randSeed() int64 {
	v, _ := rand.Int(rand.Reader, big.NewInt(1<<53))
	return v.Int64()
}

// Order asks for takes of one scene. With Compare set, every preset named
// there makes the same seeds, so the results differ only by settings.
type Order struct {
	Scene    string    `json:"scene"`
	Cast     []Role    `json:"cast"`
	Preset   int64     `json:"preset,omitempty"`
	Settings *Settings `json:"settings,omitempty"` // overrides the preset
	Count    int       `json:"count"`
	Seed     int64     `json:"seed,omitempty"`
	Compare  []int64   `json:"compare,omitempty"` // more presets to run on the same seeds
	Parent   int64     `json:"parent,omitempty"`
}

func (a *App) Order(o Order) ([]Take, error) {
	if strings.TrimSpace(o.Scene) == "" {
		return nil, fmt.Errorf("describe the scene first")
	}
	if o.Count < 1 {
		o.Count = 1
	}
	if o.Count > 50 {
		return nil, fmt.Errorf("at most 50 takes per order")
	}
	built, err := BuildPrompt(o.Scene, o.Cast, a.Store.Item)
	if err != nil {
		return nil, err
	}
	presets, err := a.Store.Presets()
	if err != nil {
		return nil, err
	}
	find := func(id int64) (*Preset, error) {
		for i := range presets {
			if presets[i].ID == id {
				return &presets[i], nil
			}
		}
		return nil, fmt.Errorf("no preset %d", id)
	}
	type variant struct {
		label string
		s     Settings
	}
	var variants []variant
	if o.Settings != nil {
		variants = append(variants, variant{"custom", *o.Settings})
	} else {
		if o.Preset == 0 && len(presets) > 0 {
			o.Preset = presets[0].ID
		}
		p, err := find(o.Preset)
		if err != nil {
			return nil, err
		}
		variants = append(variants, variant{p.Name, p.Settings})
	}
	for _, id := range o.Compare {
		p, err := find(id)
		if err != nil {
			return nil, err
		}
		variants = append(variants, variant{p.Name, p.Settings})
	}
	for i := range variants {
		if err := variants[i].s.Normalize(); err != nil {
			return nil, fmt.Errorf("%s: %w", variants[i].label, err)
		}
	}
	batch := randHex(4)
	var out []Take
	for i := 0; i < o.Count; i++ {
		seed := o.Seed + int64(i)
		if o.Seed == 0 {
			seed = randSeed()
		}
		compare := ""
		if len(variants) > 1 {
			compare = batch + "-" + strconv.Itoa(i)
		}
		for _, v := range variants {
			t := Take{Batch: batch, Parent: o.Parent, Compare: compare, Label: v.label, Scene: o.Scene, Prompt: built.Prompt,
				Cast: o.Cast, People: built.People, Settings: v.s, Seed: seed}
			if t.Cast == nil {
				t.Cast = []Role{}
			}
			if err := a.Store.AddTake(&t); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
	}
	a.Worker.Kick()
	return out, nil
}

// Again queues new takes of an existing one: same scene, cast and settings,
// new seeds. The new takes remember the one they came from.
func (a *App) Again(id int64, count int) ([]Take, error) {
	t, err := a.Store.Take(id)
	if err != nil {
		return nil, err
	}
	s := t.Settings
	return a.Order(Order{Scene: t.Scene, Cast: t.Cast, Settings: &s, Count: count, Parent: t.ID})
}
