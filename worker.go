package main

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"
)

// Worker makes the queued takes one after the other.
type Worker struct {
	Store *Store
	Comfy *Comfy
	Data  string
	kick  chan struct{}
}

func (w *Worker) Kick() {
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

func (w *Worker) Run(ctx context.Context) {
	w.kick = make(chan struct{}, 1)
	for {
		t, err := w.Store.NextTake()
		if err != nil {
			log.Printf("queue: %v", err)
		}
		if t == nil {
			select {
			case <-ctx.Done():
				return
			case <-w.kick:
			case <-time.After(30 * time.Second):
			}
			continue
		}
		start := time.Now()
		file, err := w.make(ctx, t)
		if ctx.Err() != nil {
			return // the take stays queued/running and is picked up at the next start
		}
		errText := ""
		if err != nil {
			errText = err.Error()
			log.Printf("take %d failed: %v", t.ID, err)
		} else {
			log.Printf("take %d done in %s", t.ID, time.Since(start).Round(time.Second))
		}
		if err := w.Store.Finish(t.ID, file, int(time.Since(start).Seconds()), errText); err != nil {
			log.Printf("take %d: %v", t.ID, err)
		}
	}
}

// stillName is the preview picture that belongs to a clip.
func stillName(clip string) string { return strings.TrimSuffix(clip, ".mp4") + ".png" }

func (w *Worker) make(ctx context.Context, t *Take) (string, error) {
	if err := w.Comfy.Wake(ctx); err != nil {
		return "", err
	}
	id := t.ComfyID
	if t.Status == "running" && id != "" {
		if r, err := w.Comfy.Check(ctx, id); err != nil || !r.Known {
			id = "" // ComfyUI lost the job: make it again
		}
	}
	if id == "" && t.Post != nil && !t.Post.Upscale { // a bigger version is made anew, see Graph
		src, err := w.Store.Take(t.Parent)
		if err != nil || src.File == "" {
			return "", fmt.Errorf("the clip this was to be made from is gone")
		}
		name, err := w.Comfy.Upload(ctx, filepath.Join(w.Data, "takes", filepath.Base(src.File)))
		if err != nil {
			return "", fmt.Errorf("handing the clip to ComfyUI: %w", err)
		}
		if id, err = w.Comfy.Queue(ctx, w.Comfy.PostGraph(t, name)); err != nil {
			return "", err
		}
		if err := w.Store.SetRunning(t.ID, id); err != nil {
			return "", err
		}
	}
	if id == "" {
		built, err := BuildPrompt(t.Scene, t.Cast, t.Quiet, w.Store.Item)
		if err != nil {
			return "", err
		}
		refs := make([]Ref, len(built.Refs))
		for i, r := range built.Refs {
			name, err := w.Comfy.Upload(ctx, filepath.Join(w.Data, "refs", r.File))
			if err != nil {
				return "", fmt.Errorf("reference %s: %w", r.File, err)
			}
			refs[i] = Ref{r.Media, name}
		}
		if id, err = w.Comfy.Queue(ctx, w.Comfy.Graph(t, refs)); err != nil {
			return "", err
		}
		if err := w.Store.SetRunning(t.ID, id); err != nil {
			return "", err
		}
	}
	misses := 0
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(4 * time.Second):
		}
		if err := w.Comfy.Wake(ctx); err != nil {
			return "", err
		}
		r, err := w.Comfy.Check(ctx, id)
		if err != nil || !r.Known {
			if misses++; misses > 15 {
				return "", fmt.Errorf("ComfyUI lost the job (was it restarted?)")
			}
			continue
		}
		misses = 0
		if !r.Done {
			continue
		}
		if r.Err != "" {
			return "", fmt.Errorf("%s", r.Err)
		}
		file := fmt.Sprintf("take_%06d.mp4", t.ID)
		if err := w.Comfy.Fetch(ctx, r.File, r.Subfolder, filepath.Join(w.Data, "takes", file)); err != nil {
			return "", err
		}
		if r.Still != "" { // the clip counts; a missing still only costs the preview
			if err := w.Comfy.Fetch(ctx, r.Still, r.StillDir, filepath.Join(w.Data, "takes", stillName(file))); err != nil {
				log.Printf("take %d: still: %v", t.ID, err)
			}
		}
		return file, nil
	}
}
