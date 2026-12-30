package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFrames(t *testing.T) {
	for sec, want := range map[float64]int{1: 22, 3: 73, 5: 124, 10: 243, 15: 362} {
		if got := Frames(sec); got != want {
			t.Errorf("Frames(%v) = %d, want %d", sec, got, want)
		}
	}
}

func items(list ...Item) func(int64) (*Item, error) {
	return func(id int64) (*Item, error) {
		for i := range list {
			if list[i].ID == id {
				return &list[i], nil
			}
		}
		return nil, fmt.Errorf("no item %d", id)
	}
}

func TestBuildPrompt(t *testing.T) {
	get := items(
		Item{ID: 1, Kind: "character", Name: "Mia", Description: "freckles", Assets: []Asset{{Media: "image", File: "a.png"}, {Media: "image", File: "b.png"}}},
		Item{ID: 2, Kind: "outfit", Name: "red coat", Assets: []Asset{{Media: "image", File: "c.png"}}},
		Item{ID: 3, Kind: "voice", Name: "interview", Assets: []Asset{{Media: "audio", File: "v.wav"}}},
		Item{ID: 4, Kind: "character", Name: "Jo", Assets: []Asset{{Media: "image", File: "d.png"}}},
	)
	b, err := BuildPrompt(" She waves. ", []Role{{Character: 1, Outfit: 2, Voice: 3}, {Character: 4}}, false, get)
	if err != nil {
		t.Fatal(err)
	}
	want := "Mia is the person in <Picture 1> and <Picture 2> (freckles). Mia wears the outfit shown in <Picture 3>. Mia speaks with the voice in <Audio 1>. Jo is the person in <Picture 4>.\n\nShe waves."
	if b.Prompt != want {
		t.Errorf("prompt:\n%s\nwant:\n%s", b.Prompt, want)
	}
	if len(b.Refs) != 5 || b.Refs[2].File != "c.png" || b.Refs[3].Media != "audio" || b.People != "Mia, Jo" {
		t.Errorf("refs %+v people %q", b.Refs, b.People)
	}
	many := Item{ID: 9, Kind: "character", Name: "X"}
	for i := 0; i < 10; i++ {
		many.Assets = append(many.Assets, Asset{Media: "image", File: "x"})
	}
	q, err := BuildPrompt("She waves.", []Role{{Character: 1, Outfit: 2, Voice: 3}}, true, get)
	if err != nil || strings.Contains(q.Prompt, "<Audio") || !strings.Contains(q.Prompt, "Nobody speaks") || !strings.HasSuffix(q.Prompt, "She waves.") {
		t.Fatalf("quiet prompt: %q %v", q.Prompt, err)
	}
	for _, r := range q.Refs {
		if r.Media == "audio" {
			t.Fatal("a quiet scene must not attach a voice")
		}
	}
	if _, err := BuildPrompt("s", []Role{{Character: 9}}, false, items(many)); err == nil {
		t.Error("ten pictures should be refused")
	}
}

func TestGraph(t *testing.T) {
	c := &Comfy{Text: "te", VAE: "v", AudioVAE: "a"}
	tk := &Take{ID: 7, Prompt: "p", Seed: 5, Settings: Settings{Checkpoint: "ck", Lora: "l", Steps: 8, Sampler: "s", Scheduler: "simple", Width: 768, Height: 1040, Seconds: 10, Sparse: true, Tau: 1.3, RefSize: "match"}}
	g := c.Graph(tk, []Ref{{"image", "takes/a.png"}, {"audio", "takes/v.wav"}, {"image", "takes/b.png"}})
	in := g["r2v"]["inputs"].(map[string]any)
	if in["length"] != 243 || in["ref_images.ref_image_1"] == nil || in["ref_audios.ref_audio_0"] == nil {
		t.Errorf("r2v inputs %v", in)
	}
	if m := g["sched"]["inputs"].(map[string]any)["model"].([]any); m[0] != "sparse" {
		t.Errorf("scheduler model %v", m)
	}
	if v := g["lora"]["inputs"].(map[string]any)["strength_model"]; v != 1.0 {
		t.Fatalf("lora strength %v", v)
	}
	two := *tk
	two.Settings.Lora, two.Settings.Loras = "", []Lora{{"a", 0.5}, {"b", 0.8}}
	g2 := c.Graph(&two, nil)
	if in := g2["lora2"]["inputs"].(map[string]any); in["lora_name"] != "b" || in["strength_model"] != 0.8 || in["model"].([]any)[0] != "lora" {
		t.Fatalf("second lora %v", in)
	}
	if m := g2["sparse"]["inputs"].(map[string]any)["model"].([]any); m[0] != "lora2" {
		t.Fatalf("sparse takes %v", m)
	}
	old := Settings{Checkpoint: "ck", Lora: "l", LoraStrength: 0.5, Steps: 8, Seconds: 5, Width: 768, Height: 1040}
	if err := old.Normalize(); err != nil || len(old.Loras) != 1 || old.Loras[0] != (Lora{"l", 0.5}) || old.Lora != "" {
		t.Fatalf("old lora fields not carried over: %+v %v", old, err)
	}
	if m := g["sparse"]["inputs"].(map[string]any)["model"].([]any); m[0] != "lora" {
		t.Errorf("sparse model %v", m)
	}
}

// fakeComfy answers like ComfyUI: a job is done at the second check.
func fakeComfy(t *testing.T) *httptest.Server {
	checks := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/system_stats", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) })
	mux.HandleFunc("/upload/image", func(w http.ResponseWriter, r *http.Request) {
		r.ParseMultipartForm(1 << 20)
		json.NewEncoder(w).Encode(map[string]string{"name": r.MultipartForm.File["image"][0].Filename, "subfolder": "takes"})
	})
	mux.HandleFunc("/prompt", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Prompt map[string]node `json:"prompt"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		if b.Prompt["load"] != nil {
			if b.Prompt["sharpen"] == nil || b.Prompt["up"] != nil || b.Prompt["interp"] != nil {
				t.Errorf("grade job has the wrong steps")
			}
		} else if up := b.Prompt["up"]; up != nil {
			// 768x1040 times 1.5, on the 32 grid; the last quarter of 8 steps again
			in, tail := up["inputs"].(map[string]any), b.Prompt["tail"]["inputs"].(map[string]any)
			if (in["width"] != 1152.0 || in["height"] != 1568.0) && (in["width"] != 1536.0 || in["height"] != 2080.0) || tail["step"] != 6.0 || b.Prompt["img0"] == nil {
				t.Errorf("bigger job is wrong: %v %v", in, tail)
			}
		} else if b.Prompt["img0"] == nil {
			t.Errorf("job without the reference picture")
		}
		w.Write([]byte(`{"prompt_id":"job1"}`))
	})
	mux.HandleFunc("/history/job1", func(w http.ResponseWriter, r *http.Request) {
		if checks++; checks < 2 {
			w.Write([]byte("{}"))
			return
		}
		w.Write([]byte(`{"job1":{"status":{"status_str":"success"},"outputs":{"save":{"images":[{"filename":"x.mp4","subfolder":"takes","type":"output"}]},"save_still":{"images":[{"filename":"x.png","subfolder":"takes","type":"output"}]}}}}`))
	})
	mux.HandleFunc("/queue", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"queue_running":[[0,"job1"]],"queue_pending":[]}`))
	})
	mux.HandleFunc("/view", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filename") == "x.png" {
			w.Write([]byte("still"))
			return
		}
		w.Write([]byte("video"))
	})
	return httptest.NewServer(mux)
}

func TestOrderToFinishedTake(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "refs"), 0o755)
	os.MkdirAll(filepath.Join(dir, "takes"), 0o755)
	os.WriteFile(filepath.Join(dir, "refs", "a.png"), []byte("png"), 0o644)
	store, err := OpenStore(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := fakeComfy(t)
	defer srv.Close()
	comfy := &Comfy{URL: srv.URL}
	app := &App{Store: store, Comfy: comfy, Data: dir}
	app.Worker = &Worker{Store: store, Comfy: comfy, Data: dir}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go app.Worker.Run(ctx)
	h := app.Routes()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Takes", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("POST", "/api/items", `{"kind":"character","name":"Mia"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	store.AddAsset(Asset{ItemID: 1, Media: "image", File: "a.png"})
	presets, _ := store.Presets()
	body := fmt.Sprintf(`{"scene":"She waves.","cast":[{"character":1}],"count":2,"seed":10,"compare":[%d]}`, presets[1].ID)
	rec := call("POST", "/api/takes", body)
	var made []Take
	json.Unmarshal(rec.Body.Bytes(), &made)
	if rec.Code != 200 || len(made) != 4 || made[0].Seed != made[1].Seed || made[0].Compare == "" || made[0].Compare == made[2].Compare {
		t.Fatalf("order: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		tk, _ := store.Take(made[0].ID)
		if tk.Status == "done" {
			if b, _ := os.ReadFile(filepath.Join(dir, "takes", tk.File)); string(b) != "video" {
				t.Fatalf("clip not stored: %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "takes", stillName(tk.File))); string(b) != "still" {
				t.Fatalf("still not stored: %q", b)
			}
			break
		}
		if tk.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("take: %+v", tk)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// a reworked copy is a take of its own that points at the original
	rec = call("POST", fmt.Sprintf("/api/takes/%d/post", made[0].ID), `{"upscale":true}`)
	var copyOf Take
	json.Unmarshal(rec.Body.Bytes(), &copyOf)
	if rec.Code != 200 || copyOf.Parent != made[0].ID || copyOf.Label != "1.5× size" {
		t.Fatalf("rework: %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", fmt.Sprintf("/api/takes/%d/post", made[0].ID), `{"upscale":true,"scale":2,"smooth":true}`); !strings.Contains(rec.Body.String(), `"label":"2× size, 48 fps"`) {
		t.Errorf("rework at 2x: %s", rec.Body)
	}
	if rec := call("POST", fmt.Sprintf("/api/takes/%d/post", made[0].ID), `{"grade":true}`); rec.Code != 200 {
		t.Errorf("grade only: %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", fmt.Sprintf("/api/takes/%d/post", copyOf.ID), `{"upscale":true}`); rec.Code != 400 {
		t.Errorf("bigger from a reworked clip: %d", rec.Code)
	}
	if rec := call("POST", fmt.Sprintf("/api/takes/%d/post", made[0].ID), `{}`); rec.Code != 400 {
		t.Errorf("rework with nothing picked: %d", rec.Code)
	}
	if rec := call("GET", "/api/takes?item=1&q=waves", ""); !strings.Contains(rec.Body.String(), `"people":"Mia"`) {
		t.Errorf("library filter: %s", rec.Body)
	}
	if rec := call("GET", "/api/takes?item=99", ""); !strings.Contains(rec.Body.String(), `"takes":[]`) {
		t.Errorf("library filter for nobody: %s", rec.Body)
	}
	req := httptest.NewRequest("POST", "/api/takes", strings.NewReader(body))
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Errorf("request without the header: %d", rec2.Code)
	}
}

func TestMCP(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "refs"), 0o755)
	store, err := OpenStore(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Store: store, Comfy: &Comfy{}, Token: "secret", Data: dir}
	app.Worker = &Worker{Store: store, kick: make(chan struct{}, 1)}
	h := app.Routes()
	call := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("wrong", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rec.Code != 401 {
		t.Errorf("wrong token: %d", rec.Code)
	}
	if rec := call("secret", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); !strings.Contains(rec.Body.String(), "queue_takes") {
		t.Errorf("tools/list: %s", rec.Body)
	}
	rec := call("secret", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"queue_takes","arguments":{"scene":"A dog runs.","count":2}}}`)
	if !strings.Contains(rec.Body.String(), `queued`) || strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Errorf("queue_takes: %s", rec.Body)
	}
	if c, _ := store.Counts(); c["queued"] != 2 {
		t.Errorf("counts %v", c)
	}
	tool := func(name, args string) string {
		return call("secret", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`).Body.String()
	}
	if out := tool("save_cast_item", `{"kind":"character","name":"Mia"}`); !strings.Contains(out, `{\"id\":1}`) {
		t.Fatalf("save_cast_item: %s", out)
	}
	if out := tool("add_reference", `{"item":1,"data":"cG5n","filename":"a.png"}`); !strings.Contains(out, `image`) {
		t.Errorf("add_reference: %s", out)
	}
	if out := tool("add_reference", `{"item":1,"data":"cG5n","filename":"a.wav"}`); !strings.Contains(out, `"isError":true`) {
		t.Errorf("audio for a character should be refused: %s", out)
	}
	if out := tool("add_reference", `{"item":1,"url":"http://127.0.0.1:1/a.png"}`); !strings.Contains(out, `not a public address`) {
		t.Errorf("fetch from inside should be refused: %s", out)
	}
	if out := tool("list_cast", `{}`); !strings.Contains(out, `\"references\":[1]`) {
		t.Errorf("list_cast: %s", out)
	}
	if out := tool("remove_cast", `{"item":1}`); !strings.Contains(out, `true`) {
		t.Errorf("remove_cast: %s", out)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "refs")); len(left) != 0 {
		t.Errorf("reference files left behind: %v", left)
	}
}

// A bigger version that does not fit the graphics card is made one size
// smaller instead of failing, and a failed take can be put back in the queue.
func TestOutOfMemory(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "takes"), 0o755)
	store, err := OpenStore(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	full := true // the card is too small for anything bigger
	mux := http.NewServeMux()
	mux.HandleFunc("/system_stats", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) })
	mux.HandleFunc("/prompt", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Prompt map[string]node `json:"prompt"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		if up := b.Prompt["up"]; up != nil && (up["inputs"].(map[string]any)["width"] == 1536.0 || full) {
			w.Write([]byte(`{"prompt_id":"oom"}`))
			return
		}
		w.Write([]byte(`{"prompt_id":"fine"}`))
	})
	mux.HandleFunc("/history/oom", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"oom":{"status":{"status_str":"error","messages":[["execution_error",{"node_type":"SamplerCustomAdvanced","exception_message":"Allocation on device 0 would exceed allowed memory. (out of memory)"}]]},"outputs":{}}}`))
	})
	mux.HandleFunc("/history/fine", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"fine":{"status":{"status_str":"success"},"outputs":{"save":{"images":[{"filename":"x.mp4","subfolder":"takes","type":"output"}]}}}}`))
	})
	mux.HandleFunc("/view", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("video")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	comfy := &Comfy{URL: srv.URL}
	app := &App{Store: store, Comfy: comfy, Data: dir}
	app.Worker = &Worker{Store: store, Comfy: comfy, Data: dir}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go app.Worker.Run(ctx)
	wait := func(id int64) *Take {
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			tk, err := store.Take(id)
			if err != nil {
				t.Fatal(err)
			}
			if tk.Status == "done" || tk.Status == "failed" {
				return tk
			}
			if time.Now().After(deadline) {
				t.Fatalf("take %d still %s", id, tk.Status)
			}
		}
	}
	set := Settings{Checkpoint: "ck", Steps: 8, Sampler: "s", Scheduler: "simple", Width: 768, Height: 1040, Seconds: 10}
	big := &Take{Batch: "b", Scene: "s", Prompt: "p", Settings: set, Seed: 1, Post: &Post{Upscale: true, Scale: 2}}
	big.Label = big.Post.Label()
	if err := store.AddTake(big); err != nil {
		t.Fatal(err)
	}
	app.Worker.Kick()
	// both sizes are too big: it fails, having tried the smaller one, and says why
	tk := wait(big.ID)
	if tk.Status != "failed" || tk.Post.Scale != 1.5 || !strings.Contains(tk.Error, "ran out of memory") {
		t.Fatalf("too big for the card: %+v post %+v", tk, tk.Post)
	}
	// with room for 1.5x a retry gets through, and the take says what happened
	full = false
	if err := app.Retry(big.ID); err != nil {
		t.Fatal(err)
	}
	tk = wait(big.ID)
	if tk.Status != "done" || tk.Label != "1.5× size" || tk.Post.Note == "" || tk.Error != "" {
		t.Fatalf("after the retry: %+v post %+v", tk, tk.Post)
	}
	if err := app.Retry(big.ID); err == nil {
		t.Error("a finished take must not be retried")
	}
}

// Deleting a take removes its files everywhere, the sync removes what was
// left by takes deleted earlier, and nothing else in ComfyUI's folders goes.
func TestCleaner(t *testing.T) {
	dir := t.TempDir()
	c := &Cleaner{Media: filepath.Join(dir, "media"), Out: filepath.Join(dir, "out"), In: filepath.Join(dir, "in")}
	put := func(names ...string) {
		for _, n := range names {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, n)), 0o755)
			os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
		}
	}
	has := func(n string) bool { _, err := os.Stat(filepath.Join(dir, n)); return err == nil }
	put("media/takes/take_000001.mp4", "media/takes/take_000001.png", "media/takes/take_000002.mp4", "media/takes/take_000003.mp4",
		"media/refs/character_1_abc123.png",
		"out/takes/take_000001_00001_.mp4", "out/takes/still_000001_00001_.png", "out/takes/take_000001_00002_.mp4",
		"out/takes/take_000002_00001_.mp4", "out/takes/take_000003_00001_.mp4", "out/takes/still_000003_00001_.png",
		"out/takes/my_own_render.mp4", "out/takes/take_000010_00001_.mp4", "out/ComfyUI_00001_.png", "out/other/take_000003_00001_.mp4",
		"in/takes/take_000001.mp4", "in/takes/take_000003.mp4", "in/takes/character_1_abc123.png", "in/takes/voice_9_ffee00.wav", "in/takes/src.mp4", "in/example.png")
	c.Take(1)
	for _, n := range []string{"media/takes/take_000001.mp4", "media/takes/take_000001.png", "out/takes/take_000001_00001_.mp4", "out/takes/still_000001_00001_.png", "out/takes/take_000001_00002_.mp4", "in/takes/take_000001.mp4"} {
		if has(n) {
			t.Errorf("%s is still there after deleting take 1", n)
		}
	}
	if !has("out/takes/take_000010_00001_.mp4") || !has("out/takes/take_000002_00001_.mp4") {
		t.Error("deleting take 1 took files of other takes")
	}
	put("out/takes/take_000004_00001_.mp4") // take 4 exists, but its clip never reached us: ComfyUI's is the only one
	c.Sync(map[int64]bool{2: false, 4: false, 10: true})
	if !has("out/takes/take_000004_00001_.mp4") {
		t.Error("the only copy of a clip was removed")
	} // take 2 is finished, 10 is being made; take 3 was deleted earlier, voice 9 too
	if has("out/takes/take_000002_00001_.mp4") {
		t.Error("ComfyUI's copy of a finished take is still there")
	}
	for _, n := range []string{"media/takes/take_000003.mp4", "out/takes/take_000003_00001_.mp4", "out/takes/still_000003_00001_.png", "in/takes/take_000003.mp4", "in/takes/voice_9_ffee00.wav"} {
		if has(n) {
			t.Errorf("%s survived the sync", n)
		}
	}
	for _, n := range []string{"media/takes/take_000002.mp4", "media/refs/character_1_abc123.png", "out/takes/take_000010_00001_.mp4",
		"out/takes/my_own_render.mp4", "out/ComfyUI_00001_.png", "out/other/take_000003_00001_.mp4", "in/takes/character_1_abc123.png", "in/takes/src.mp4", "in/example.png"} {
		if !has(n) {
			t.Errorf("%s must not be removed", n)
		}
	}
	put("out/takes/take_000010_00002_.mp4", "out/takes/take_000011_00001_.mp4")
	if c.Made(10); has("out/takes/take_000010_00001_.mp4") || has("out/takes/take_000010_00002_.mp4") || !has("out/takes/take_000011_00001_.mp4") || !has("media/takes/take_000002.mp4") {
		t.Error("after fetching take 10 only ComfyUI's copies of take 10 should go")
	}
	c.Refs([]string{"character_1_abc123.png"})
	if has("media/refs/character_1_abc123.png") || has("in/takes/character_1_abc123.png") {
		t.Error("a deleted reference is still there")
	}
	(&Cleaner{Media: filepath.Join(dir, "media")}).Sync(map[int64]bool{}) // folders not mounted: must not fail
}
