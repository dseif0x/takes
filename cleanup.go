package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// ComfyUI keeps a copy of every clip it makes (output/takes) and of every
// file handed to it (input/takes), and offers no way to delete them. takes
// has its own copy of all of them, so with the two folders mounted
// (COMFY_OUTPUT_DIR, COMFY_INPUT_DIR: ComfyUI's output and input folder) it
// removes ComfyUI's copy of a clip as soon as it has fetched it, and the
// handed-over files when a take or a reference is deleted. Sync does the
// same for what was left before, or while the folders were away.
//
// Only files takes itself put there are touched: they are told by name.
type Cleaner struct {
	Media string // where takes keeps its own clips and references
	Out   string // ComfyUI's output folder, "" = not mounted
	In    string // ComfyUI's input folder, "" = not mounted
}

var (
	madeName   = regexp.MustCompile(`^(?:take|still)_(\d{6})_\d+_\.[a-z0-9]+$`)        // ComfyUI's clip or still of a take
	clipName   = regexp.MustCompile(`^take_(\d{6})\.[a-z0-9]+$`)                       // a take's clip or still as takes names it
	handedName = regexp.MustCompile(`^(?:character|outfit|voice)_\d+_[0-9a-f]+\.\w+$`) // a reference file
)

func takeOf(re *regexp.Regexp, name string) (int64, bool) {
	m := re.FindStringSubmatch(name)
	if m == nil {
		return 0, false
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id, true
}

// sweep removes the files in dir that gone picks, and says how many.
func sweep(dir string, gone func(name string) bool) int {
	if dir == "" {
		return 0
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("cleaning %s: %v", dir, err)
		}
		return 0
	}
	n := 0
	for _, e := range list {
		if e.IsDir() || !gone(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			log.Printf("cleaning %s: %v", dir, err)
			continue
		}
		n++
	}
	return n
}

func sub(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "takes")
}

// Take removes every file of one take: its clip and still, and ComfyUI's copies.
func (c *Cleaner) Take(id int64) {
	is := func(re *regexp.Regexp) func(string) bool {
		return func(name string) bool { got, ok := takeOf(re, name); return ok && got == id }
	}
	sweep(filepath.Join(c.Media, "takes"), is(clipName))
	sweep(sub(c.Out), is(madeName))
	sweep(sub(c.In), is(clipName))
}

// Refs removes reference files, and the copies ComfyUI was handed.
func (c *Cleaner) Refs(files []string) {
	for _, f := range files {
		f = filepath.Base(f)
		os.Remove(filepath.Join(c.Media, "refs", f))
		if c.In != "" {
			os.Remove(filepath.Join(sub(c.In), f))
		}
	}
}

// Made removes ComfyUI's copy of a take's clip and still. It is called once
// takes has fetched them: from then on ComfyUI's copy is only a duplicate.
func (c *Cleaner) Made(id int64) {
	sweep(sub(c.Out), func(name string) bool { got, ok := takeOf(madeName, name); return ok && got == id })
}

// Sync removes what belongs to takes and references that no longer exist,
// and ComfyUI's copies of clips that takes has already fetched. takes maps
// every take that exists to whether it is still waiting or being made.
func (c *Cleaner) Sync(takes map[int64]bool) {
	gone := func(re *regexp.Regexp) func(string) bool {
		return func(name string) bool {
			id, ok := takeOf(re, name)
			_, exists := takes[id]
			return ok && !exists
		}
	}
	own := sweep(filepath.Join(c.Media, "takes"), gone(clipName))
	out := sweep(sub(c.Out), func(name string) bool {
		id, ok := takeOf(madeName, name)
		if !ok {
			return false
		}
		busy, exists := takes[id]
		if !exists {
			return true
		}
		if busy {
			return false // not fetched yet
		}
		// a duplicate only if our own clip is really there
		_, err := os.Stat(filepath.Join(c.Media, "takes", fmt.Sprintf("take_%06d.mp4", id)))
		return err == nil
	})
	in := sweep(sub(c.In), gone(clipName))
	in += sweep(sub(c.In), func(name string) bool {
		if !handedName.MatchString(name) {
			return false
		}
		_, err := os.Stat(filepath.Join(c.Media, "refs", name))
		return os.IsNotExist(err)
	})
	if own+out+in > 0 {
		log.Printf("cleaned up: %d files of deleted takes, %d copies in ComfyUI's output, %d in ComfyUI's input", own, out, in)
	}
}
