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
	"time"
)

//go:embed web
var webFS embed.FS

type App struct {
	Store  *Store
	Comfy  *Comfy
	Worker *Worker
	Data   string
	Clean  *Cleaner
	Token  string // bearer token for /mcp; empty = open
}

// Models lists the model files ComfyUI has. The last list is kept on disk, so
// the page does not have to wait for a sleeping ComfyUI to start; a list that
// is known is returned at once and brought up to date behind the scenes when
// ComfyUI happens to be awake.
func (a *App) Models(ctx context.Context) (map[string][]string, error) {
	file := filepath.Join(a.Data, "models.json")
	fetch := func(ctx context.Context) (map[string][]string, error) {
		m, err := a.Comfy.Models(ctx)
		if err == nil {
			if b, e := json.Marshal(m); e == nil {
				os.WriteFile(file, b, 0o644)
			}
		}
		return m, err
	}
	var known map[string][]string
	if b, err := os.ReadFile(file); err == nil && json.Unmarshal(b, &known) == nil && len(known["checkpoints"]) > 0 {
		short, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if m, err := fetch(short); err == nil {
			return m, nil
		}
		return known, nil
	}
	if err := a.Comfy.Wake(ctx); err != nil {
		return nil, err
	}
	return fetch(ctx)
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
		URL:          strings.TrimRight(env("COMFY_URL", "http://127.0.0.1:8188"), "/"),
		WakeURL:      os.Getenv("COMFY_WAKE_URL"),
		Text:         env("H3_TEXT_ENCODER", "qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors"),
		VAE:          env("H3_VIDEO_VAE", "minimax_h3_video_vae_int8_convrot.safetensors"),
		AudioVAE:     env("H3_AUDIO_VAE", "minimax_h3_audio_vae_fp32.safetensors"),
		Upscaler:     env("H3_LATENT_UPSCALER", "minimax_h3_latent_upscaler_3d_v1_bf16.safetensors"),
		Interpolator: env("POST_INTERPOLATION_MODEL", "rife_v4.26.safetensors"),
	}
	app := &App{Store: store, Comfy: comfy, Data: media, Token: os.Getenv("MCP_TOKEN"),
		Clean: &Cleaner{Media: media, Out: os.Getenv("COMFY_OUTPUT_DIR"), In: os.Getenv("COMFY_INPUT_DIR")}}
	if ids, err := store.TakeIDs(); err != nil {
		log.Printf("sync: %v", err)
	} else {
		go app.Clean.Sync(ids) // what earlier deletes and takes left behind
	}
	app.Worker = &Worker{Store: store, Comfy: comfy, Data: media, Clean: app.Clean}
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
		return a.Models(r.Context())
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
		added := 0
		for _, fh := range r.MultipartForm.File["file"] {
			src, err := fh.Open()
			if err != nil {
				return nil, err
			}
			_, err = a.AddReference(it, fh.Filename, src)
			src.Close()
			if err != nil {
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
		b, err := BuildPrompt(o.Scene, o.Cast, o.Quiet, a.Store.Item)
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
	api("POST /api/takes/{id}/retry", func(r *http.Request) (any, error) { return ok, a.Retry(id(r)) })
	api("POST /api/takes/retry", func(r *http.Request) (any, error) {
		failed, err := a.Store.Takes(TakeFilter{Status: "failed", Limit: 500})
		if err != nil {
			return nil, err
		}
		n := 0
		for _, t := range failed {
			if a.Retry(t.ID) == nil {
				n++
			}
		}
		return map[string]int{"retried": n}, nil
	})
	api("POST /api/takes/{id}/post", func(r *http.Request) (any, error) {
		var p Post
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			return nil, err
		}
		return a.PostProcess(id(r), p)
	})
	api("DELETE /api/takes/{id}", func(r *http.Request) (any, error) {
		t, err := a.Store.Take(id(r))
		if err != nil {
			return nil, err
		}
		if t.Status == "running" {
			return nil, fmt.Errorf("this take is being made right now")
		}
		if err := a.Store.DeleteTake(t.ID); err != nil {
			return nil, err
		}
		a.cleaner().Take(t.ID)
		return ok, nil
	})
	return mux
}

// AddReference stores a reference file for an item: pictures for characters
// and outfits, audio for voices. The file type is taken from the name.
func (a *App) AddReference(it *Item, filename string, src io.Reader) (*Asset, error) {
	want, exts := "image", map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true}
	if it.Kind == "voice" {
		want, exts = "audio", map[string]bool{".wav": true, ".mp3": true, ".flac": true, ".ogg": true, ".m4a": true}
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if !exts[ext] {
		return nil, fmt.Errorf("%s: a %s needs %s files", filename, it.Kind, want)
	}
	name := fmt.Sprintf("%s_%d_%s%s", it.Kind, it.ID, randHex(6), ext)
	path := filepath.Join(a.Data, "refs", name)
	dst, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(dst, io.LimitReader(src, maxReference+1))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxReference {
		err = fmt.Errorf("%s: larger than %d MB", filename, maxReference>>20)
	}
	if err == nil && n == 0 {
		err = fmt.Errorf("%s: empty file", filename)
	}
	if err != nil {
		os.Remove(path)
		return nil, err
	}
	as := Asset{ItemID: it.ID, Media: want, File: name}
	if as.ID, err = a.Store.AddAsset(as); err != nil {
		os.Remove(path)
		return nil, err
	}
	return &as, nil
}

const maxReference = 64 << 20

func (a *App) removeRefs(files []string) { a.cleaner().Refs(files) }

func (a *App) cleaner() *Cleaner {
	if a.Clean == nil {
		a.Clean = &Cleaner{Media: a.Data}
	}
	return a.Clean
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
	Quiet    bool      `json:"quiet,omitempty"` // nobody speaks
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
	built, err := BuildPrompt(o.Scene, o.Cast, o.Quiet, a.Store.Item)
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
			t := Take{Batch: batch, Parent: o.Parent, Compare: compare, Label: v.label, Scene: o.Scene, Quiet: o.Quiet, Prompt: built.Prompt,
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

// maxPostBytes bounds the frames a rework holds in memory at once (ComfyUI
// keeps them as 32-bit floats): above it the job is refused, not tried.
const maxPostBytes = 24 << 30

// PostProcess queues a reworked copy of a finished clip: bigger, smoother,
// graded. The copy is a take of its own that remembers where it came from.
func (a *App) PostProcess(id int64, p Post) (*Take, error) {
	scale := p.Scale
	if !p.Upscale && !p.Smooth && !p.Grade {
		return nil, fmt.Errorf("pick at least one of upscale, smooth, grade")
	}
	src, err := a.Store.Take(id)
	if err != nil {
		return nil, err
	}
	if src.Status != "done" {
		return nil, fmt.Errorf("this take has no clip yet")
	}
	if p.Upscale && src.Post != nil {
		return nil, fmt.Errorf("a bigger version is made from the original take, not from a reworked clip")
	}
	if src.Post != nil && src.Post.Smooth && p.Smooth {
		return nil, fmt.Errorf("this clip was already made smoother; start from the original take")
	}
	if p.Scale = 0; p.Upscale {
		// 1.5 unless 2 is asked for
		if p.Scale = 1.5; scale == 2 {
			p.Scale = 2
		}
	}
	s := src.Settings
	frames, w, h := int64(Frames(s.Seconds)), int64(s.Width), int64(s.Height)
	if src.Post != nil && src.Post.Smooth || p.Smooth {
		frames *= 2
	}
	if src.Post != nil && src.Post.Upscale {
		w, h = w*2, h*2
	}
	if p.Upscale {
		w, h = int64(scaled(s.Width, p.Scale)), int64(scaled(s.Height, p.Scale))
	}
	if frames*w*h*12 > maxPostBytes {
		return nil, fmt.Errorf("too large to rework in one go (%d frames at %d×%d); pick fewer steps", frames, w, h)
	}
	t := Take{Batch: randHex(4), Parent: src.ID, Label: p.Label(), Scene: src.Scene, Prompt: src.Prompt, Cast: src.Cast, Quiet: src.Quiet, People: src.People,
		Settings: s, Seed: src.Seed, Post: &p}
	if err := a.Store.AddTake(&t); err != nil {
		return nil, err
	}
	a.Worker.Kick()
	return &t, nil
}

// Again queues new takes of an existing one: same scene, cast and settings,
// new seeds. The new takes remember the one they came from.
// Retry puts a failed take back in the queue with everything as it was.
func (a *App) Retry(id int64) error {
	t, err := a.Store.Take(id)
	if err != nil {
		return err
	}
	if t.Status != "failed" {
		return fmt.Errorf("only a failed take can be tried again")
	}
	if err := a.Store.Requeue(id, nil); err != nil {
		return err
	}
	a.Worker.Kick()
	return nil
}

func (a *App) Again(id int64, count int) ([]Take, error) {
	t, err := a.Store.Take(id)
	if err != nil {
		return nil, err
	}
	if t.Post != nil {
		return nil, fmt.Errorf("this is a reworked clip; make more takes from the original")
	}
	s := t.Settings
	return a.Order(Order{Scene: t.Scene, Cast: t.Cast, Quiet: t.Quiet, Settings: &s, Count: count, Parent: t.ID})
}
