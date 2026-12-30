package main

import (
	"fmt"
	"math"
	"strings"
)

// Ref is one reference file as it is handed to the model, in citation order.
type Ref struct {
	Media string // image | audio
	File  string
}

// Built is a scene put together from the cast: the prompt with its
// citations, and the reference files in the order the prompt cites them.
type Built struct {
	Prompt string
	Refs   []Ref
	People string
}

const maxPictures, maxAudios = 9, 3

const quietLine = "Nobody speaks in this scene: no dialogue, no narration, no voice-over, no singing. The only sound is what the place and the actions make."

// BuildPrompt puts the cast in front of the scene text. Every character,
// outfit and voice is introduced with the reference files that show it
// (<Picture n>, <Audio n>), numbered in the order they are attached.
// A quiet scene leaves the voices out and tells the model that nobody speaks;
// without that line it tends to make people talk anyway.
func BuildPrompt(scene string, cast []Role, quiet bool, item func(int64) (*Item, error)) (*Built, error) {
	b := &Built{}
	var lines, names []string
	pic, aud := 0, 0
	cite := func(it *Item, media, tag string, n *int, max int) (string, error) {
		var tags []string
		for _, a := range it.Assets {
			if a.Media != media {
				continue
			}
			if *n >= max {
				return "", fmt.Errorf("too many reference files: the model takes at most %d pictures and %d audio clips per scene", maxPictures, maxAudios)
			}
			*n++
			b.Refs = append(b.Refs, Ref{media, a.File})
			tags = append(tags, fmt.Sprintf("<%s %d>", tag, *n))
		}
		return joinAnd(tags), nil
	}
	for _, r := range cast {
		c, err := item(r.Character)
		if err != nil {
			return nil, err
		}
		names = append(names, c.Name)
		tags, err := cite(c, "image", "Picture", &pic, maxPictures)
		if err != nil {
			return nil, err
		}
		line := c.Name
		if tags != "" {
			line = fmt.Sprintf("%s is the person in %s", c.Name, tags)
		}
		if d := strings.TrimSpace(c.Description); d != "" {
			line += " (" + d + ")"
		}
		lines = append(lines, line+".")
		if r.Outfit != 0 {
			o, err := item(r.Outfit)
			if err != nil {
				return nil, err
			}
			tags, err := cite(o, "image", "Picture", &pic, maxPictures)
			if err != nil {
				return nil, err
			}
			line := fmt.Sprintf("%s wears %s", c.Name, o.Name)
			if tags != "" {
				line = fmt.Sprintf("%s wears the outfit shown in %s", c.Name, tags)
			}
			if d := strings.TrimSpace(o.Description); d != "" {
				line += " (" + d + ")"
			}
			lines = append(lines, line+".")
		}
		if r.Voice != 0 && !quiet {
			v, err := item(r.Voice)
			if err != nil {
				return nil, err
			}
			tags, err := cite(v, "audio", "Audio", &aud, maxAudios)
			if err != nil {
				return nil, err
			}
			if tags != "" {
				lines = append(lines, fmt.Sprintf("%s speaks with the voice in %s.", c.Name, tags))
			}
		}
	}
	if quiet {
		lines = append(lines, quietLine)
	}
	b.People = strings.Join(names, ", ")
	b.Prompt = strings.TrimSpace(strings.Join(lines, " ") + "\n\n" + strings.TrimSpace(scene))
	return b, nil
}

func joinAnd(s []string) string {
	switch len(s) {
	case 0:
		return ""
	case 1:
		return s[0]
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// Frames turns seconds into a frame count the model accepts: 24 fps on a
// grid of 17k+5 frames.
func Frames(seconds float64) int {
	n := int(math.Round(seconds * 24))
	k := int(math.Round(float64(n-5) / 17))
	if k < 1 {
		k = 1
	}
	return 17*k + 5
}

// Normalize fills gaps and snaps sizes to what the model accepts.
func (s *Settings) Normalize() error {
	if s.Checkpoint == "" {
		return fmt.Errorf("no checkpoint chosen")
	}
	if s.Steps < 1 || s.Steps > 60 {
		return fmt.Errorf("steps must be between 1 and 60")
	}
	if s.Seconds < 1 || s.Seconds > 15 {
		return fmt.Errorf("length must be between 1 and 15 seconds")
	}
	snap := func(v int) int { return int(math.Round(float64(v)/16)) * 16 }
	s.Width, s.Height = snap(s.Width), snap(s.Height)
	if s.Width < 256 || s.Height < 256 || s.Width > 2048 || s.Height > 2048 {
		return fmt.Errorf("width and height must be between 256 and 2048")
	}
	if s.Sampler == "" {
		s.Sampler = "res_multistep"
	}
	if s.Scheduler == "" {
		s.Scheduler = "simple"
	}
	loras := []Lora{}
	for _, l := range s.AllLoras() {
		if l.Name = strings.TrimSpace(l.Name); l.Name == "" {
			continue
		}
		if l.Strength <= 0 || l.Strength > 2 {
			l.Strength = 1
		}
		loras = append(loras, l)
	}
	if len(loras) > 8 {
		return fmt.Errorf("at most 8 LoRAs")
	}
	s.Loras, s.Lora, s.LoraStrength = loras, "", 0
	if s.Tau <= 0 {
		s.Tau = 1.3
	}
	if s.RefSize != "max" {
		s.RefSize = "match"
	}
	return nil
}
