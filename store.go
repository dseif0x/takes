package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Item is a character, an outfit or a voice: a name, a description and
// reference files (pictures, or audio for a voice).
type Item struct {
	ID          int64   `json:"id"`
	Kind        string  `json:"kind"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Assets      []Asset `json:"assets"`
}

type Asset struct {
	ID     int64  `json:"id"`
	ItemID int64  `json:"item_id"`
	Media  string `json:"media"` // image | audio
	File   string `json:"file"`  // name below <data>/refs
}

// Role is one person in a scene: who, wearing what, with which voice.
type Role struct {
	Character int64 `json:"character"`
	Outfit    int64 `json:"outfit,omitempty"`
	Voice     int64 `json:"voice,omitempty"`
}

// Settings are the generation settings of a take.
// Lora is one LoRA file and how strongly it is applied.
type Lora struct {
	Name     string  `json:"name"`
	Strength float64 `json:"strength"`
}

// AllLoras is the list to apply, in order. Settings saved before there was a
// list carry a single LoRA in the old fields.
func (s Settings) AllLoras() []Lora {
	if len(s.Loras) == 0 && s.Lora != "" {
		st := s.LoraStrength
		if st <= 0 {
			st = 1
		}
		return []Lora{{s.Lora, st}}
	}
	return s.Loras
}

type Settings struct {
	Checkpoint   string  `json:"checkpoint"`
	Loras        []Lora  `json:"loras"`
	Lora         string  `json:"lora,omitempty"`          // from before a preset could have several; see AllLoras
	LoraStrength float64 `json:"lora_strength,omitempty"` // 0 means full strength
	Steps        int     `json:"steps"`
	Sampler      string  `json:"sampler"`
	Scheduler    string  `json:"scheduler"`
	Width        int     `json:"width"`
	Height       int     `json:"height"`
	Seconds      float64 `json:"seconds"`
	Sparse       bool    `json:"sparse"`
	Tau          float64 `json:"tau"`
	RefSize      string  `json:"ref_size"`
}

// Post says what to do to a finished clip. A take with Post set is made
// from its parent's clip instead of from a prompt.
type Post struct {
	Upscale bool    `json:"upscale"`         // bigger, with a second sampling pass that adds detail
	Scale   float64 `json:"scale,omitempty"` // 1.5 or 2
	Smooth  bool    `json:"smooth"`          // twice the frames (48 fps)
	Grade   bool    `json:"grade"`           // a little more contrast and sharpness
	Note    string  `json:"note,omitempty"`  // what was changed along the way, e.g. a smaller size because the larger did not fit
}

func (p Post) Label() string {
	var parts []string
	if p.Upscale {
		if p.Scale == 1.5 {
			parts = append(parts, "1.5× size")
		} else {
			parts = append(parts, "2× size")
		}
	}
	if p.Smooth {
		parts = append(parts, "48 fps")
	}
	if p.Grade {
		parts = append(parts, "graded")
	}
	return strings.Join(parts, ", ")
}

type Preset struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Settings Settings `json:"settings"`
}

type Note struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	Tags    string `json:"tags"`
	Enabled bool   `json:"enabled"`
	Created string `json:"created"`
}

type Take struct {
	ID       int64    `json:"id"`
	Batch    string   `json:"batch"`
	Parent   int64    `json:"parent,omitempty"`
	Compare  string   `json:"compare,omitempty"` // takes sharing this were made to be compared
	Label    string   `json:"label,omitempty"`   // preset name
	Status   string   `json:"status"`            // queued | running | done | failed
	Scene    string   `json:"scene"`
	Prompt   string   `json:"prompt"`
	Cast     []Role   `json:"cast"`
	Quiet    bool     `json:"quiet,omitempty"` // nobody speaks: no voices attached, and the prompt says so
	People   string   `json:"people"`          // names, for display and search
	Settings Settings `json:"settings"`
	Post     *Post    `json:"post,omitempty"`
	Seed     int64    `json:"seed"`
	ComfyID  string   `json:"comfy_id,omitempty"`
	File     string   `json:"file,omitempty"`
	Seconds  int      `json:"gen_seconds,omitempty"`
	Rating   int      `json:"rating"` // -1 rejected, 0 none, 1 keeper
	Note     string   `json:"note"`
	Error    string   `json:"error,omitempty"`
	Created  string   `json:"created"`
	Finished string   `json:"finished,omitempty"`
}

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS items (id INTEGER PRIMARY KEY, kind TEXT NOT NULL, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS assets (id INTEGER PRIMARY KEY, item_id INTEGER NOT NULL, media TEXT NOT NULL, file TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS presets (id INTEGER PRIMARY KEY, name TEXT NOT NULL, settings TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL, body TEXT NOT NULL, tags TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1, created TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS takes (id INTEGER PRIMARY KEY, batch TEXT NOT NULL, parent INTEGER NOT NULL DEFAULT 0, compare TEXT NOT NULL DEFAULT '', label TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL, scene TEXT NOT NULL, prompt TEXT NOT NULL, roles TEXT NOT NULL, people TEXT NOT NULL DEFAULT '', settings TEXT NOT NULL, seed INTEGER NOT NULL,
  comfy_id TEXT NOT NULL DEFAULT '', file TEXT NOT NULL DEFAULT '', seconds INTEGER NOT NULL DEFAULT 0, rating INTEGER NOT NULL DEFAULT 0, note TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '', created TEXT NOT NULL, finished TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS takes_status ON takes(status);
`

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	// Added after the first release; fails harmlessly when it is there.
	db.Exec(`ALTER TABLE takes ADD COLUMN post TEXT NOT NULL DEFAULT ''`)
	db.Exec(`ALTER TABLE takes ADD COLUMN quiet INTEGER NOT NULL DEFAULT 0`)
	s := &Store{db}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM presets`).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		for _, p := range defaultPresets() {
			if _, err := s.SavePreset(p); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func (s *Store) Items(kind string) ([]Item, error) {
	q, args := `SELECT id, kind, name, description FROM items`, []any{}
	if kind != "" {
		q += ` WHERE kind = ?`
		args = append(args, kind)
	}
	rows, err := s.db.Query(q+` ORDER BY name`, args...)
	if err != nil {
		return nil, err
	}
	out := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Kind, &it.Name, &it.Description); err != nil {
			return nil, err
		}
		it.Assets = []Asset{}
		out = append(out, it)
	}
	rows.Close()
	ar, err := s.db.Query(`SELECT id, item_id, media, file FROM assets ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer ar.Close()
	idx := map[int64]int{}
	for i, it := range out {
		idx[it.ID] = i
	}
	for ar.Next() {
		var a Asset
		if err := ar.Scan(&a.ID, &a.ItemID, &a.Media, &a.File); err != nil {
			return nil, err
		}
		if i, ok := idx[a.ItemID]; ok {
			out[i].Assets = append(out[i].Assets, a)
		}
	}
	return out, nil
}

func (s *Store) Item(id int64) (*Item, error) {
	items, err := s.Items("")
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].ID == id {
			return &items[i], nil
		}
	}
	return nil, fmt.Errorf("no item %d", id)
}

func (s *Store) SaveItem(it Item) (int64, error) {
	if it.ID == 0 {
		r, err := s.db.Exec(`INSERT INTO items (kind, name, description) VALUES (?,?,?)`, it.Kind, it.Name, it.Description)
		if err != nil {
			return 0, err
		}
		return r.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE items SET name = ?, description = ? WHERE id = ?`, it.Name, it.Description, it.ID)
	return it.ID, err
}

func (s *Store) DeleteItem(id int64) ([]string, error) {
	files, err := s.assetFiles(`item_id = ?`, id)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`DELETE FROM assets WHERE item_id = ?`, id); err != nil {
		return nil, err
	}
	_, err = s.db.Exec(`DELETE FROM items WHERE id = ?`, id)
	return files, err
}

func (s *Store) AddAsset(a Asset) (int64, error) {
	r, err := s.db.Exec(`INSERT INTO assets (item_id, media, file) VALUES (?,?,?)`, a.ItemID, a.Media, a.File)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Store) DeleteAsset(id int64) ([]string, error) {
	files, err := s.assetFiles(`id = ?`, id)
	if err != nil {
		return nil, err
	}
	_, err = s.db.Exec(`DELETE FROM assets WHERE id = ?`, id)
	return files, err
}

func (s *Store) assetFiles(where string, arg any) ([]string, error) {
	rows, err := s.db.Query(`SELECT file FROM assets WHERE `+where, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func (s *Store) Presets() ([]Preset, error) {
	rows, err := s.db.Query(`SELECT id, name, settings FROM presets ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Preset{}
	for rows.Next() {
		var p Preset
		var js string
		if err := rows.Scan(&p.ID, &p.Name, &js); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(js), &p.Settings); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) SavePreset(p Preset) (int64, error) {
	js, _ := json.Marshal(p.Settings)
	if p.ID == 0 {
		r, err := s.db.Exec(`INSERT INTO presets (name, settings) VALUES (?,?)`, p.Name, string(js))
		if err != nil {
			return 0, err
		}
		return r.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE presets SET name = ?, settings = ? WHERE id = ?`, p.Name, string(js), p.ID)
	return p.ID, err
}

func (s *Store) DeletePreset(id int64) error {
	_, err := s.db.Exec(`DELETE FROM presets WHERE id = ?`, id)
	return err
}

func (s *Store) Notes(onlyEnabled bool) ([]Note, error) {
	q := `SELECT id, title, body, tags, enabled, created FROM notes`
	if onlyEnabled {
		q += ` WHERE enabled = 1`
	}
	rows, err := s.db.Query(q + ` ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Title, &n.Body, &n.Tags, &n.Enabled, &n.Created); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *Store) SaveNote(n Note) (int64, error) {
	if n.ID == 0 {
		r, err := s.db.Exec(`INSERT INTO notes (title, body, tags, enabled, created) VALUES (?,?,?,?,?)`, n.Title, n.Body, n.Tags, n.Enabled, now())
		if err != nil {
			return 0, err
		}
		return r.LastInsertId()
	}
	_, err := s.db.Exec(`UPDATE notes SET title = ?, body = ?, tags = ?, enabled = ? WHERE id = ?`, n.Title, n.Body, n.Tags, n.Enabled, n.ID)
	return n.ID, err
}

func (s *Store) DeleteNote(id int64) error {
	_, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, id)
	return err
}

const takeCols = `id, batch, parent, compare, label, status, scene, prompt, roles, people, settings, seed, comfy_id, file, seconds, rating, note, error, created, finished, post, quiet`

func scanTake(sc interface{ Scan(...any) error }) (*Take, error) {
	var t Take
	var cast, set, post string
	if err := sc.Scan(&t.ID, &t.Batch, &t.Parent, &t.Compare, &t.Label, &t.Status, &t.Scene, &t.Prompt, &cast, &t.People, &set, &t.Seed,
		&t.ComfyID, &t.File, &t.Seconds, &t.Rating, &t.Note, &t.Error, &t.Created, &t.Finished, &post, &t.Quiet); err != nil {
		return nil, err
	}
	if post != "" {
		t.Post = &Post{}
		if err := json.Unmarshal([]byte(post), t.Post); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal([]byte(cast), &t.Cast); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(set), &t.Settings); err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) AddTake(t *Take) error {
	cast, _ := json.Marshal(t.Cast)
	set, _ := json.Marshal(t.Settings)
	t.Created, t.Status = now(), "queued"
	post := ""
	if t.Post != nil {
		b, _ := json.Marshal(t.Post)
		post = string(b)
	}
	r, err := s.db.Exec(`INSERT INTO takes (batch, parent, compare, label, status, scene, prompt, roles, people, settings, seed, created, post, quiet) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.Batch, t.Parent, t.Compare, t.Label, t.Status, t.Scene, t.Prompt, string(cast), t.People, string(set), t.Seed, t.Created, post, t.Quiet)
	if err != nil {
		return err
	}
	t.ID, err = r.LastInsertId()
	return err
}

func (s *Store) Take(id int64) (*Take, error) {
	return scanTake(s.db.QueryRow(`SELECT `+takeCols+` FROM takes WHERE id = ?`, id))
}

// TakeFilter narrows the library; zero values mean "any".
type TakeFilter struct {
	Status    string
	Query     string // words in scene, prompt, names or note
	Item      int64  // a character, outfit or voice that takes part
	MinRating int
	HasRating bool
	Compare   string
	Limit     int
	Offset    int
}

func (s *Store) Takes(f TakeFilter) ([]Take, error) {
	var where []string
	var args []any
	if f.Status != "" {
		where = append(where, `status = ?`)
		args = append(args, f.Status)
	}
	if f.HasRating {
		where = append(where, `rating >= ?`)
		args = append(args, f.MinRating)
	}
	if f.Compare != "" {
		where = append(where, `compare = ?`)
		args = append(args, f.Compare)
	}
	for _, w := range strings.Fields(f.Query) {
		where = append(where, `(scene LIKE ? OR prompt LIKE ? OR people LIKE ? OR note LIKE ? OR label LIKE ?)`)
		p := "%" + w + "%"
		args = append(args, p, p, p, p, p)
	}
	if f.Item != 0 {
		where = append(where, `EXISTS (SELECT 1 FROM json_each(takes.roles) r WHERE json_extract(r.value,'$.character') = ?1 OR json_extract(r.value,'$.outfit') = ?1 OR json_extract(r.value,'$.voice') = ?1)`)
		where[len(where)-1] = strings.ReplaceAll(where[len(where)-1], "?1", fmt.Sprint(f.Item))
	}
	q := `SELECT ` + takeCols + ` FROM takes`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 60
	}
	q += fmt.Sprintf(` ORDER BY id DESC LIMIT %d OFFSET %d`, f.Limit, f.Offset)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Take{}
	for rows.Next() {
		t, err := scanTake(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, nil
}

// NextTake returns the take to work on: one that was running when the app
// stopped, else the oldest queued one.
func (s *Store) NextTake() (*Take, error) {
	t, err := scanTake(s.db.QueryRow(`SELECT ` + takeCols + ` FROM takes WHERE status IN ('running','queued') ORDER BY status = 'running' DESC, id LIMIT 1`))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

func (s *Store) SetRunning(id int64, comfyID string) error {
	_, err := s.db.Exec(`UPDATE takes SET status = 'running', comfy_id = ? WHERE id = ?`, comfyID, id)
	return err
}

func (s *Store) Finish(id int64, file string, seconds int, errText string) error {
	status := "done"
	if errText != "" {
		status = "failed"
	}
	_, err := s.db.Exec(`UPDATE takes SET status = ?, file = ?, seconds = ?, error = ?, finished = ? WHERE id = ?`, status, file, seconds, errText, now(), id)
	return err
}

// Requeue puts a take back in the queue, as if it had never been started.
// With a post it also replaces what is to be done to the clip.
func (s *Store) Requeue(id int64, p *Post) error {
	if p != nil {
		b, _ := json.Marshal(p)
		if _, err := s.db.Exec(`UPDATE takes SET post = ?, label = ? WHERE id = ?`, string(b), p.Label(), id); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`UPDATE takes SET status = 'queued', comfy_id = '', file = '', error = '', finished = '' WHERE id = ?`, id)
	return err
}

func (s *Store) Rate(id int64, rating int, note *string) error {
	if note != nil {
		_, err := s.db.Exec(`UPDATE takes SET rating = ?, note = ? WHERE id = ?`, rating, *note, id)
		return err
	}
	_, err := s.db.Exec(`UPDATE takes SET rating = ? WHERE id = ?`, rating, id)
	return err
}

// TakeIDs lists the takes that exist, with whether each is still waiting or being made.
func (s *Store) TakeIDs() (map[int64]bool, error) {
	rows, err := s.db.Query(`SELECT id, status IN ('queued','running') FROM takes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[int64]bool{}
	for rows.Next() {
		var id int64
		var busy bool
		if err := rows.Scan(&id, &busy); err != nil {
			return nil, err
		}
		ids[id] = busy
	}
	return ids, rows.Err()
}

func (s *Store) DeleteTake(id int64) error {
	_, err := s.db.Exec(`DELETE FROM takes WHERE id = ?`, id)
	return err
}

func (s *Store) Counts() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT status, count(*) FROM takes GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{"queued": 0, "running": 0, "done": 0, "failed": 0}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, nil
}

func defaultPresets() []Preset {
	base := Settings{Steps: 8, Sampler: "res_multistep", Scheduler: "simple", Width: 768, Height: 1040, Seconds: 5, Sparse: true, Tau: 1.3, RefSize: "match"}
	prism := base
	prism.Checkpoint = "Minimax-h3_Singularity_x_10Eros-Max_PRISM_int8.safetensors"
	turbo := base
	turbo.Checkpoint, turbo.Lora, turbo.Steps = "minimax_h3_ref2va_pruned_w6a8.safetensors", "minimax_h3_ref2v_turbo_4step_v0.1_comfyui_bf16.safetensors", 4
	draft := turbo
	draft.Width, draft.Height = 480, 832
	return []Preset{{Name: "PRISM, 8 steps", Settings: prism}, {Name: "Official, turbo 4 steps", Settings: turbo}, {Name: "Draft (small, turbo)", Settings: draft}}
}
