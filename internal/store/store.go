// Package store keeps the state in SQLite: problems with their follow-up, counts per hour,
// the timeline of each problem, and the commands the CLI leaves for the service.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure Go: the binary stays static

	"github.com/MJAZ93/AlwaysDevOPS/internal/triage"
)

const File = "alwaysdevops.db"

type Store struct {
	db  *sql.DB
	dir string
}

const schema = `
CREATE TABLE IF NOT EXISTS problems (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL, source TEXT NOT NULL, title TEXT NOT NULL, tag TEXT,
	status TEXT NOT NULL DEFAULT 'open',
	first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, total INTEGER NOT NULL,
	first_version TEXT, last_version TEXT, fixed_version TEXT, fixed_at INTEGER,
	note TEXT, regressions INTEGER NOT NULL DEFAULT 0,
	data TEXT NOT NULL -- the rest of the problem (samples, context, mail state) as JSON
);
CREATE INDEX IF NOT EXISTS problems_status ON problems(status, last_seen);
CREATE TABLE IF NOT EXISTS hours (
	problem TEXT NOT NULL, hour INTEGER NOT NULL, n INTEGER NOT NULL,
	PRIMARY KEY (problem, hour)
);
CREATE TABLE IF NOT EXISTS timeline (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	problem TEXT NOT NULL, at INTEGER NOT NULL, kind TEXT NOT NULL, detail TEXT
);
CREATE INDEX IF NOT EXISTS timeline_problem ON timeline(problem, at);
CREATE TABLE IF NOT EXISTS commands (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	problem TEXT NOT NULL, kind TEXT NOT NULL, note TEXT, at INTEGER NOT NULL,
	done_at INTEGER, error TEXT
);
CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT NOT NULL);
`

// Open opens (and creates) dir/alwaysdevops.db.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.Join(dir, File) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	return &Store{db: db, dir: dir}, nil
}

// OpenReadOnly is for the CLI while the service runs.
func OpenReadOnly(dir string) (*Store, error) {
	p := filepath.Join(dir, File)
	if _, err := os.Stat(p); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+p+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	return &Store{db: db, dir: dir}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Load reads the state; on the first open it migrates an old state.json.
func (s *Store) Load() (*triage.State, error) {
	var blob string
	err := s.db.QueryRow(`SELECT v FROM kv WHERE k = 'state'`).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := os.Stat(filepath.Join(s.dir, "state.json")); err == nil {
			st, err := triage.LoadState(s.dir)
			if err != nil {
				return nil, err
			}
			if err := s.Save(st); err != nil {
				return nil, err
			}
			os.Rename(filepath.Join(s.dir, "state.json"), filepath.Join(s.dir, "state.json.migrated"))
			return st, nil
		}
		return triage.NewState(), nil
	}
	if err != nil {
		return nil, err
	}
	st := triage.NewState()
	if err := json.Unmarshal([]byte(blob), st); err != nil {
		return nil, err
	}
	if st.FPs == nil {
		st.FPs = map[string]*triage.FP{}
	}
	rows, err := s.db.Query(`SELECT data FROM problems`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return nil, err
		}
		f := &triage.FP{}
		if json.Unmarshal([]byte(d), f) == nil {
			f.Hours = map[int64]int{}
			st.FPs[f.ID] = f
		}
	}
	rows.Close()
	hr, err := s.db.Query(`SELECT problem, hour, n FROM hours`)
	if err != nil {
		return nil, err
	}
	defer hr.Close()
	for hr.Next() {
		var id string
		var h int64
		var n int
		if err := hr.Scan(&id, &h, &n); err != nil {
			return nil, err
		}
		if f := st.FPs[id]; f != nil {
			f.Hours[h] = n
		}
	}
	return st, normalise(st)
}

func normalise(st *triage.State) error {
	fresh := triage.NewState()
	if st.Positions == nil {
		st.Positions = fresh.Positions
	}
	if st.Incidents == nil {
		st.Incidents = fresh.Incidents
	}
	if st.Probes == nil {
		st.Probes = fresh.Probes
	}
	if st.Day.HTTP == nil {
		st.Day.HTTP = map[string]int{}
	}
	return nil
}

// Save writes everything in one transaction and drains st.Events into the timeline.
func (s *Store) Save(st *triage.State) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rest := *st
	rest.FPs = nil
	blob, err := json.Marshal(rest)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO kv(k, v) VALUES('state', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, string(blob)); err != nil {
		return err
	}

	ids := map[string]bool{}
	up, err := tx.Prepare(`INSERT INTO problems(id, kind, source, title, tag, status, first_seen, last_seen, total,
		first_version, last_version, fixed_version, fixed_at, note, regressions, data)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET kind=excluded.kind, source=excluded.source, title=excluded.title, tag=excluded.tag,
		status=excluded.status, first_seen=excluded.first_seen, last_seen=excluded.last_seen, total=excluded.total,
		first_version=excluded.first_version, last_version=excluded.last_version, fixed_version=excluded.fixed_version,
		fixed_at=excluded.fixed_at, note=excluded.note, regressions=excluded.regressions, data=excluded.data`)
	if err != nil {
		return err
	}
	defer up.Close()
	for id, f := range st.FPs {
		ids[id] = true
		hours := f.Hours
		f.Hours = nil
		d, err := json.Marshal(f)
		f.Hours = hours
		if err != nil {
			return err
		}
		status := f.Status
		if status == "" {
			status = triage.StatusOpen
		}
		if _, err := up.Exec(id, f.Kind, f.Source, f.Title, f.Tag, status, f.FirstSeen.Unix(), f.LastSeen.Unix(), f.Total,
			f.FirstVersion, f.LastVersion, f.FixedVersion, unix(f.FixedAt), f.Note, f.Regressions, string(d)); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM hours WHERE problem = ?`, id); err != nil {
			return err
		}
		for h, n := range hours {
			if _, err := tx.Exec(`INSERT INTO hours(problem, hour, n) VALUES(?,?,?)`, id, h, n); err != nil {
				return err
			}
		}
	}
	// problems the engine forgot (30 days quiet) leave the table; their timeline stays
	rows, err := tx.Query(`SELECT id FROM problems`)
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		if !ids[id] {
			gone = append(gone, id)
		}
	}
	rows.Close()
	for _, id := range gone {
		tx.Exec(`DELETE FROM problems WHERE id = ?`, id)
		tx.Exec(`DELETE FROM hours WHERE problem = ?`, id)
	}
	for _, ev := range st.Events {
		if _, err := tx.Exec(`INSERT INTO timeline(problem, at, kind, detail) VALUES(?,?,?,?)`, ev.Problem, ev.At.Unix(), ev.Kind, ev.Detail); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	st.Events = nil
	return nil
}

// AddCommand leaves an instruction for the running service (CLI side).
func (s *Store) AddCommand(problem, kind, note string) error {
	_, err := s.db.Exec(`INSERT INTO commands(problem, kind, note, at) VALUES(?,?,?,?)`, problem, kind, note, time.Now().Unix())
	return err
}

// PendingCommands returns commands not applied yet, oldest first (service side).
func (s *Store) PendingCommands() ([]triage.Command, error) {
	rows, err := s.db.Query(`SELECT id, problem, kind, COALESCE(note,''), at FROM commands WHERE done_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []triage.Command
	for rows.Next() {
		var c triage.Command
		var at int64
		if err := rows.Scan(&c.ID, &c.Problem, &c.Kind, &c.Note, &at); err != nil {
			return nil, err
		}
		c.At = time.Unix(at, 0)
		out = append(out, c)
	}
	return out, nil
}

func (s *Store) DoneCommand(id int64, cmdErr error) error {
	var msg any
	if cmdErr != nil {
		msg = cmdErr.Error()
	}
	_, err := s.db.Exec(`UPDATE commands SET done_at = ?, error = ? WHERE id = ?`, time.Now().Unix(), msg, id)
	return err
}

// Row is one problem as the CLI shows it.
type Row struct {
	ID, Kind, Source, Title, Status     string
	FirstSeen, LastSeen, FixedAt        time.Time
	Total, Regressions, Last24h         int
	FirstVersion, LastVersion, FixedVer string
	Note                                string
}

// Problems lists problems, most recent first.
func (s *Store) Problems() ([]Row, error) {
	since := time.Now().Add(-24*time.Hour).Unix() / 3600
	rows, err := s.db.Query(`SELECT p.id, p.kind, p.source, p.title, p.status, p.first_seen, p.last_seen, COALESCE(p.fixed_at,0),
		p.total, p.regressions, COALESCE(p.first_version,''), COALESCE(p.last_version,''), COALESCE(p.fixed_version,''), COALESCE(p.note,''),
		COALESCE((SELECT SUM(n) FROM hours h WHERE h.problem = p.id AND h.hour >= ?), 0)
		FROM problems p ORDER BY p.last_seen DESC`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		var fs, ls, fa int64
		if err := rows.Scan(&r.ID, &r.Kind, &r.Source, &r.Title, &r.Status, &fs, &ls, &fa, &r.Total, &r.Regressions,
			&r.FirstVersion, &r.LastVersion, &r.FixedVer, &r.Note, &r.Last24h); err != nil {
			return nil, err
		}
		r.FirstSeen, r.LastSeen = time.Unix(fs, 0), time.Unix(ls, 0)
		if fa > 0 {
			r.FixedAt = time.Unix(fa, 0)
		}
		out = append(out, r)
	}
	return out, nil
}

// Problem returns one problem with its full data (samples, paths).
func (s *Store) Problem(id string) (*triage.FP, error) {
	var d string
	if err := s.db.QueryRow(`SELECT data FROM problems WHERE id = ?`, id).Scan(&d); err != nil {
		return nil, err
	}
	f := &triage.FP{}
	return f, json.Unmarshal([]byte(d), f)
}

// Timeline of one problem, oldest first.
func (s *Store) Timeline(id string) ([]triage.Event, error) {
	rows, err := s.db.Query(`SELECT at, kind, COALESCE(detail,'') FROM timeline WHERE problem = ? ORDER BY at, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []triage.Event
	for rows.Next() {
		var at int64
		e := triage.Event{Problem: id}
		if err := rows.Scan(&at, &e.Kind, &e.Detail); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0)
		out = append(out, e)
	}
	return out, nil
}

// State returns the non-problem part of the state (version, probes, incidents) for the CLI.
func (s *Store) State() (*triage.State, error) {
	var blob string
	if err := s.db.QueryRow(`SELECT v FROM kv WHERE k = 'state'`).Scan(&blob); err != nil {
		return nil, err
	}
	st := triage.NewState()
	return st, json.Unmarshal([]byte(blob), st)
}

func unix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}
