package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Comfy talks to a ComfyUI server. WakeURL, when set, is fetched before work
// and once a minute during it: for setups that scale ComfyUI to zero (e.g.
// Sablier's blocking strategy) it starts the server and keeps it up.
type Comfy struct {
	URL, WakeURL string
	Text, VAE    string // text encoder and video VAE file names
	AudioVAE     string
	Upscaler     string // the model's latent upscaler, in latent_upscale_models
	Interpolator string // model in frame_interpolation
	hc           *http.Client
	lastWake     time.Time
}

func (c *Comfy) client() *http.Client {
	if c.hc == nil {
		c.hc = &http.Client{Timeout: 5 * time.Minute}
	}
	return c.hc
}

// Wake makes sure the server answers; it is cheap when called often.
func (c *Comfy) Wake(ctx context.Context) error {
	if c.WakeURL != "" && time.Since(c.lastWake) > time.Minute {
		req, _ := http.NewRequestWithContext(ctx, "GET", c.WakeURL, nil)
		resp, err := c.client().Do(req)
		if err != nil {
			return fmt.Errorf("waking ComfyUI: %w", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("waking ComfyUI: %s", resp.Status)
		}
		c.lastWake = time.Now()
	}
	var err error
	for i := 0; i < 36; i++ {
		if err = c.get(ctx, "/system_stats", nil); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return fmt.Errorf("ComfyUI does not answer: %w", err)
}

func (c *Comfy) get(ctx context.Context, path string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", c.URL+path, nil)
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: %s", path, resp.Status)
	}
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Upload puts a reference file into ComfyUI's input folder (subfolder
// "takes") and returns the name its loader nodes use.
func (c *Comfy) Upload(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreateFormFile("image", filepath.Base(path))
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	w.WriteField("subfolder", "takes")
	w.WriteField("overwrite", "true")
	w.Close()
	req, _ := http.NewRequestWithContext(ctx, "POST", c.URL+"/upload/image", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return "", fmt.Errorf("upload: %s %s", resp.Status, b)
	}
	var r struct{ Name, Subfolder string }
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", err
	}
	if r.Subfolder != "" {
		return r.Subfolder + "/" + r.Name, nil
	}
	return r.Name, nil
}

type node map[string]any

func n(class string, inputs map[string]any) node {
	return node{"class_type": class, "inputs": inputs}
}
func link(id string, slot int) []any { return []any{id, slot} }

// Graph builds the ComfyUI job for one take: MiniMax H3 reference-to-video
// with audio, one pass. refs are the uploaded names in citation order.
func (c *Comfy) Graph(t *Take, refs []Ref) map[string]node {
	s := t.Settings
	g := map[string]node{
		"unet":  n("UNETLoader", map[string]any{"unet_name": s.Checkpoint, "weight_dtype": "default"}),
		"clip":  n("CLIPLoader", map[string]any{"clip_name": c.Text, "type": "minimax", "device": "default"}),
		"vae":   n("VAELoader", map[string]any{"vae_name": c.VAE}),
		"avae":  n("VAELoader", map[string]any{"vae_name": c.AudioVAE}),
		"noise": n("RandomNoise", map[string]any{"noise_seed": t.Seed}),
		"ks":    n("KSamplerSelect", map[string]any{"sampler_name": s.Sampler}),
	}
	r2v := map[string]any{"clip": link("clip", 0), "prompt": t.Prompt, "width": s.Width, "height": s.Height, "length": Frames(s.Seconds),
		"ref_image_size": s.RefSize, "vae": link("vae", 0), "audio_vae": link("avae", 0)}
	img, aud := 0, 0
	for _, r := range refs {
		if r.Media == "audio" {
			id := fmt.Sprintf("aud%d", aud)
			g[id] = n("LoadAudio", map[string]any{"audio": r.File})
			r2v[fmt.Sprintf("ref_audios.ref_audio_%d", aud)] = link(id, 0)
			aud++
		} else {
			id := fmt.Sprintf("img%d", img)
			g[id] = n("LoadImage", map[string]any{"image": r.File})
			r2v[fmt.Sprintf("ref_images.ref_image_%d", img)] = link(id, 0)
			img++
		}
	}
	g["r2v"] = n("MiniMaxH3ReferenceToVideo", r2v)
	model := link("unet", 0)
	for i, l := range s.AllLoras() { // one after the other, each on top of the last
		id := "lora"
		if i > 0 {
			id = fmt.Sprintf("lora%d", i+1)
		}
		g[id] = n("LoraLoaderModelOnly", map[string]any{"model": model, "lora_name": l.Name, "strength_model": l.Strength})
		model = link(id, 0)
	}
	if s.Sparse {
		g["sparse"] = n("BlockSparseAttention", map[string]any{"model": model, "selection": "sol-attn", "selection.tau": s.Tau, "start_percent": 0.2,
			"end_percent": 1.0, "dense_blocks": "", "min_tokens": 12288, "extra_tokens": 256, "sink_conditioning": "exact_kv_and_rows", "verbose": false})
		model = link("sparse", 0)
	}
	g["sched"] = n("BasicScheduler", map[string]any{"model": model, "scheduler": s.Scheduler, "steps": s.Steps, "denoise": 1.0})
	g["guide"] = n("BasicGuider", map[string]any{"model": model, "conditioning": link("r2v", 0)})
	g["sample"] = n("SamplerCustomAdvanced", map[string]any{"noise": link("noise", 0), "guider": link("guide", 0), "sampler": link("ks", 0),
		"sigmas": link("sched", 0), "latent_image": link("r2v", 1)})
	latent := link("sample", 0)
	if p := t.Post; p != nil && p.Upscale {
		// Bigger: the model's own latent upscaler, then the last quarter of the steps again at the new size.
		// That adds real detail (an image upscaler only sharpens) at the price of small changes.
		again := max(1, s.Steps/4)
		g["up_model"] = n("LatentUpscaleModelLoader", map[string]any{"model_name": c.Upscaler})
		g["up"] = n("MiniMaxH3LatentUpscaleWithModel", map[string]any{"model": link("up_model", 0), "samples": latent,
			"width": scaled(s.Width, p.Scale), "height": scaled(s.Height, p.Scale)})
		g["tail"] = n("SplitSigmas", map[string]any{"sigmas": link("sched", 0), "step": s.Steps - again})
		g["sample2"] = n("SamplerCustomAdvanced", map[string]any{"noise": link("noise", 0), "guider": link("guide", 0), "sampler": link("ks", 0),
			"sigmas": link("tail", 1), "latent_image": link("up", 0)})
		latent = link("sample2", 0)
	}
	g["video"] = n("VAEDecode", map[string]any{"samples": latent, "vae": link("vae", 0)})
	g["audio"] = n("VAEDecodeAudio", map[string]any{"samples": link("sample", 0), "vae": link("avae", 0)})
	c.finish(g, t, link("video", 0), link("audio", 0))
	return g
}

// scaled is a side length times the factor, on the 32 pixel grid the upscaler wants.
func scaled(v int, by float64) int {
	return max(32, int(float64(v)*by/32+0.5)*32)
}

// PostGraph is the job that reworks a finished clip without making it again.
func (c *Comfy) PostGraph(t *Take, src string) map[string]node {
	g := map[string]node{
		"load":  n("LoadVideo", map[string]any{"file": src}),
		"parts": n("GetVideoComponents", map[string]any{"video": link("load", 0)}),
	}
	c.finish(g, t, link("parts", 0), link("parts", 1))
	return g
}

// finish adds what comes after the frames exist: grade, smoother motion, the still and the saved clip.
func (c *Comfy) finish(g map[string]node, t *Take, img, audio []any) {
	fps, s := 24.0, t.Settings
	if p := t.Post; p != nil && p.Grade {
		g["contrast"] = n("AdjustContrast", map[string]any{"images": img, "factor": 1.08})
		img = link("contrast", 0)
		if !p.Upscale { // a bigger version is sharp already, and sharpening frames that large does not fit a 12 GB card
			g["sharpen"] = n("ImageSharpen", map[string]any{"image": img, "sharpen_radius": 1, "sigma": 0.6, "alpha": 0.4})
			img = link("sharpen", 0)
		}
	}
	if p := t.Post; p != nil && p.Smooth {
		g["interp_model"] = n("FrameInterpolationModelLoader", map[string]any{"model_name": c.Interpolator})
		g["interp"] = n("FrameInterpolate", map[string]any{"interp_model": link("interp_model", 0), "images": img, "multiplier": 2})
		img, fps = link("interp", 0), 48.0
	}
	// A small still for the library: phones show no frame of a video before it plays.
	tw := 240
	g["frame"] = n("ImageFromBatch", map[string]any{"image": img, "batch_index": 12, "length": 1})
	g["small"] = n("ImageScale", map[string]any{"image": link("frame", 0), "upscale_method": "area", "width": tw, "height": tw * s.Height / s.Width, "crop": "disabled"})
	g["save_still"] = n("SaveImage", map[string]any{"images": link("small", 0), "filename_prefix": fmt.Sprintf("takes/still_%06d", t.ID)})
	g["clip_out"] = n("CreateVideo", map[string]any{"images": img, "audio": audio, "fps": fps})
	g["save"] = n("SaveVideo", map[string]any{"video": link("clip_out", 0), "filename_prefix": fmt.Sprintf("takes/take_%06d", t.ID), "format": "auto", "codec": "auto"})
}

func (c *Comfy) Queue(ctx context.Context, g map[string]node) (string, error) {
	body, _ := json.Marshal(map[string]any{"prompt": g, "client_id": "takes"})
	req, _ := http.NewRequestWithContext(ctx, "POST", c.URL+"/prompt", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("ComfyUI refused the job: %s", comfyError(b))
	}
	var r struct {
		PromptID string `json:"prompt_id"`
	}
	if err := json.Unmarshal(b, &r); err != nil || r.PromptID == "" {
		return "", fmt.Errorf("ComfyUI gave no job id: %s", clip(string(b), 300))
	}
	return r.PromptID, nil
}

// comfyError pulls the readable part out of a validation answer.
func comfyError(b []byte) string {
	var r struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		NodeErrors map[string]struct {
			ClassType string `json:"class_type"`
			Errors    []struct {
				Message string `json:"message"`
				Details string `json:"details"`
			} `json:"errors"`
		} `json:"node_errors"`
	}
	if json.Unmarshal(b, &r) != nil || r.Error.Message == "" {
		return clip(string(b), 400)
	}
	parts := []string{r.Error.Message}
	for _, ne := range r.NodeErrors {
		for _, e := range ne.Errors {
			parts = append(parts, fmt.Sprintf("%s: %s %s", ne.ClassType, e.Message, e.Details))
		}
	}
	return clip(strings.Join(parts, "; "), 600)
}

func clip(s string, max int) string {
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// Result is the state of a job: Done false while ComfyUI still works on it.
type Result struct {
	Done, Known     bool
	Err             string
	File, Subfolder string
	Still, StillDir string
}

// Check asks ComfyUI about a job. Known is false when ComfyUI has neither
// finished nor queued it (it was restarted and lost the job).
func (c *Comfy) Check(ctx context.Context, id string) (*Result, error) {
	var hist map[string]struct {
		Status struct {
			Str      string  `json:"status_str"`
			Messages [][]any `json:"messages"`
		} `json:"status"`
		Outputs map[string]struct {
			Images []struct {
				Filename, Subfolder, Type string
			} `json:"images"`
		} `json:"outputs"`
	}
	if err := c.get(ctx, "/history/"+url.PathEscape(id), &hist); err != nil {
		return nil, err
	}
	if h, ok := hist[id]; ok {
		r := &Result{Done: true, Known: true}
		for id, o := range h.Outputs {
			for _, f := range o.Images {
				if id == "save_still" {
					r.Still, r.StillDir = f.Filename, f.Subfolder
				} else if id == "save" {
					r.File, r.Subfolder = f.Filename, f.Subfolder
				}
			}
		}
		if h.Status.Str != "success" || r.File == "" {
			r.Err = "ComfyUI: generation failed"
			for _, m := range h.Status.Messages {
				if len(m) == 2 && m[0] == "execution_error" {
					if d, ok := m[1].(map[string]any); ok {
						r.Err = clip(fmt.Sprintf("%v: %v", d["node_type"], d["exception_message"]), 600)
					}
				}
			}
		}
		return r, nil
	}
	var q struct {
		Running [][]any `json:"queue_running"`
		Pending [][]any `json:"queue_pending"`
	}
	if err := c.get(ctx, "/queue", &q); err != nil {
		return nil, err
	}
	for _, e := range append(q.Running, q.Pending...) {
		if len(e) > 1 && e[1] == id {
			return &Result{Known: true}, nil
		}
	}
	return &Result{}, nil
}

// Fetch copies a finished file from ComfyUI's output folder to dst.
func (c *Comfy) Fetch(ctx context.Context, file, subfolder, dst string) error {
	q := url.Values{"filename": {file}, "subfolder": {subfolder}, "type": {"output"}}
	req, _ := http.NewRequestWithContext(ctx, "GET", c.URL+"/view?"+q.Encode(), nil)
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("fetching %s: %s", file, resp.Status)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// Models lists the checkpoint and LoRA files ComfyUI offers.
func (c *Comfy) Models(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	for key, folder := range map[string]string{"checkpoints": "diffusion_models", "loras": "loras"} {
		var names []string
		if err := c.get(ctx, "/models/"+folder, &names); err != nil {
			return nil, err
		}
		out[key] = names
	}
	return out, nil
}
