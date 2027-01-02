package pkg

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/ente/cli/internal/api"
	"github.com/ente/cli/internal/api/models"
	"github.com/ente/cli/pkg/model"
)

const (
	clusterIDAlphabet  = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	clusterIDLength    = 22
	peopleFixAttempts  = 4
	peopleFixTimeout   = 2 * time.Minute
	maxPeopleFixLineSz = 1 << 20
)

type PeopleFixOptions struct {
	// Write applies the changes. Without it they are only reported.
	Write bool
}

// faceFix moves one face to another person. From lists the people the caller
// believes own the face; any other owner is a conflict. An empty To only
// removes the face. Ignore also gives it to a new hidden person without a name,
// as "ignore" does in the apps, so that clustering can't assign it again.
type faceFix struct {
	Face   string   `json:"face"`
	From   []string `json:"from"`
	To     string   `json:"to"`
	Ignore bool     `json:"ignore,omitempty"`
}

type peopleFixRequest struct {
	ID    string    `json:"id"`
	Faces []faceFix `json:"faces"`
}

type personChange struct {
	Person  string   `json:"person"`
	Name    string   `json:"name"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Created marks a new ignored person, whose ID is empty until it is written.
	Created bool `json:"created,omitempty"`
}

type peopleFixResponse struct {
	ID       string         `json:"id,omitempty"`
	OK       bool           `json:"ok"`
	Ready    bool           `json:"ready,omitempty"`
	DryRun   bool           `json:"dryRun,omitempty"`
	People   int            `json:"people,omitempty"`
	Changes  []personChange `json:"changes,omitempty"`
	Error    string         `json:"error,omitempty"`
	Conflict bool           `json:"conflict,omitempty"`
}

// fixConflictError means that the request does not match the current people, so
// that retrying it cannot succeed.
type fixConflictError struct{ msg string }

func (e *fixConflictError) Error() string { return e.msg }

// livePeople mirrors the account's people and is kept current with diffs.
type livePeople struct {
	byID  map[string]ExportedPerson
	since int64
}

// isIgnored reports whether the person only stands for ignored faces.
func isIgnored(s personSummary) bool {
	return s.IsHidden && normalizedName(s.Name) == ""
}

// newIgnoredPerson returns the person JSON that the apps write for "ignore".
func newIgnoredPerson(faces []string) ([]byte, error) {
	id, err := newClusterID()
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"name":             "",
		"assigned":         []any{map[string]any{"id": id, "faces": faces}},
		"isHidden":         true,
		"isPinned":         false,
		"hideFromMemories": false,
	})
}

// facesOf returns the faces that count as assigned to the person.
func facesOf(s personSummary) map[string]bool {
	rejected := map[string]bool{}
	for _, id := range s.RejectedFaceIDs {
		rejected[id] = true
	}
	faces := map[string]bool{}
	for _, c := range s.Assigned {
		for _, id := range c.Faces {
			if !rejected[id] {
				faces[id] = true
			}
		}
	}
	return faces
}

// planFaceFixes returns the changes that the fixes require, the people that
// gain faces first: if a later write fails, no face is left without a person.
func planFaceFixes(people map[string]ExportedPerson, fixes []faceFix) ([]personChange, error) {
	if len(fixes) == 0 {
		return nil, &fixConflictError{"no faces given"}
	}
	wanted := map[string]bool{}
	for _, f := range fixes {
		if _, ok := faceFileID(f.Face); !ok {
			return nil, &fixConflictError{fmt.Sprintf("invalid face ID %q", f.Face)}
		}
		if wanted[f.Face] {
			return nil, &fixConflictError{fmt.Sprintf("face %s is listed twice", f.Face)}
		}
		wanted[f.Face] = true
		if f.Ignore && f.To != "" {
			return nil, &fixConflictError{fmt.Sprintf("face %s cannot be both ignored and assigned", f.Face)}
		}
		if _, ok := people[f.To]; f.To != "" && !ok {
			return nil, &fixConflictError{fmt.Sprintf("target person %s does not exist any more", f.To)}
		}
	}

	owners := map[string][]string{}
	for id, p := range people {
		for face := range facesOf(summarize(p.Data)) {
			if wanted[face] {
				owners[face] = append(owners[face], id)
			}
		}
	}

	changes := map[string]*personChange{}
	change := func(id string) *personChange {
		if changes[id] == nil {
			changes[id] = &personChange{Person: id, Name: summarize(people[id].Data).displayName()}
		}
		return changes[id]
	}
	var created []personChange
	for _, f := range fixes {
		alreadyIgnored := false
		for _, owner := range owners[f.Face] {
			if owner == f.To {
				continue
			}
			ignored := isIgnored(summarize(people[owner].Data))
			if f.Ignore && ignored {
				alreadyIgnored = true
				continue
			}
			// Taking a face from an ignored person takes it from nobody.
			if !ignored && !slices.Contains(f.From, owner) {
				return nil, &fixConflictError{fmt.Sprintf("face %s now belongs to %s", f.Face, summarize(people[owner].Data).displayName())}
			}
			c := change(owner)
			c.Removed = append(c.Removed, f.Face)
		}
		if f.To != "" && !slices.Contains(owners[f.Face], f.To) {
			c := change(f.To)
			c.Added = append(c.Added, f.Face)
		}
		if f.Ignore && !alreadyIgnored {
			created = append(created, personChange{Name: "(ignored)", Added: []string{f.Face}, Created: true})
		}
	}

	out := make([]personChange, 0, len(changes)+len(created))
	out = append(out, created...)
	for _, c := range changes {
		out = append(out, *c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if gi, gj := len(out[i].Added) > 0, len(out[j].Added) > 0; gi != gj {
			return gi
		}
		return out[i].Person < out[j].Person
	})
	return out, nil
}

// applyPersonChange edits the person JSON the way the mobile app does: removed
// faces leave their clusters and are recorded as rejected, added faces form a
// new cluster. Fields that we don't know pass through unchanged.
func applyPersonChange(data json.RawMessage, c personChange) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // keep file IDs exact
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid person JSON: %w", err)
	}
	if m == nil {
		return nil, errors.New("invalid person JSON: not an object")
	}
	list := func(parent map[string]any, field string) ([]any, error) {
		v, ok := parent[field]
		if !ok || v == nil {
			return []any{}, nil
		}
		l, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("invalid person JSON: %s is not a list", field)
		}
		return l, nil
	}

	// An added face may still be listed in a cluster, hidden by a rejection.
	// Remove it there too, so that it ends up in exactly one cluster.
	moved := map[string]bool{}
	for _, f := range append(slices.Clone(c.Removed), c.Added...) {
		moved[f] = true
	}
	without := func(faces []any) []any {
		kept := make([]any, 0, len(faces))
		for _, f := range faces {
			if s, ok := f.(string); !ok || !moved[s] {
				kept = append(kept, f)
			}
		}
		return kept
	}

	assigned, err := list(m, "assigned")
	if err != nil {
		return nil, err
	}
	clusters := make([]any, 0, len(assigned)+1)
	for _, v := range assigned {
		cluster, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("invalid person JSON: cluster is not an object")
		}
		faces, err := list(cluster, "faces")
		if err != nil {
			return nil, err
		}
		kept := without(faces)
		if len(kept) == 0 && len(faces) > 0 {
			continue
		}
		cluster["faces"] = kept
		clusters = append(clusters, cluster)
	}
	if len(c.Added) > 0 {
		id, err := newClusterID()
		if err != nil {
			return nil, err
		}
		clusters = append(clusters, map[string]any{"id": id, "faces": c.Added})
	}

	rejected, err := list(m, "rejectedFaceIDs")
	if err != nil {
		return nil, err
	}
	rejected = without(rejected)
	for _, f := range c.Removed {
		rejected = append(rejected, f)
	}
	m["assigned"] = clusters
	m["rejectedFaceIDs"] = rejected
	return json.Marshal(m)
}

func newClusterID() (string, error) {
	id := []byte("cluster_")
	for range clusterIDLength {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(clusterIDAlphabet))))
		if err != nil {
			return "", err
		}
		id = append(id, clusterIDAlphabet[n.Int64()])
	}
	return string(id), nil
}

// syncPeople pulls the changes since the last call.
func (c *ClICtrl) syncPeople(ctx context.Context, key []byte, live *livePeople) error {
	for {
		page, err := c.Client.GetEntityDiff(ctx, cgroupEntityType, live.since, entityDiffLimit)
		if err != nil {
			return fmt.Errorf("fetch people: %w", err)
		}
		for _, e := range page {
			live.since = max(live.since, e.UpdatedAt)
			if prev, ok := live.byID[e.ID]; ok && prev.UpdatedAt >= e.UpdatedAt {
				continue
			}
			if e.IsDeleted || e.EncryptedData == nil || e.Header == nil {
				delete(live.byID, e.ID)
				continue
			}
			plain, err := decryptEntity(*e.EncryptedData, *e.Header, key)
			if err != nil {
				return fmt.Errorf("decrypt person %s: %w", e.ID, err)
			}
			if !json.Valid(plain) {
				return fmt.Errorf("person %s is not valid JSON", e.ID)
			}
			live.byID[e.ID] = ExportedPerson{ID: e.ID, UpdatedAt: e.UpdatedAt, Data: plain}
		}
		if len(page) < entityDiffLimit {
			return nil
		}
	}
}

// fixFaces applies one request. People changed elsewhere in the meantime are
// never overwritten: the server rejects the write, and we plan again.
func (c *ClICtrl) fixFaces(ctx context.Context, key []byte, live *livePeople, req peopleFixRequest, write bool) ([]personChange, error) {
	var done []personChange
	for attempt := 1; ; attempt++ {
		if err := c.syncPeople(ctx, key, live); err != nil {
			return done, err
		}
		changes, err := planFaceFixes(live.byID, req.Faces)
		if err != nil || !write {
			return changes, err
		}
		stale := false
		for _, ch := range changes {
			if ch.Created {
				data, err := newIgnoredPerson(ch.Added)
				if err != nil {
					return done, err
				}
				enc, header, err := encryptEntity(data, key)
				if err != nil {
					return done, fmt.Errorf("encrypt ignored person: %w", err)
				}
				res, err := c.Client.CreateEntity(ctx, cgroupEntityType, enc, header)
				if err != nil {
					return done, fmt.Errorf("create ignored person: %w", err)
				}
				ch.Person = res.ID
				live.byID[res.ID] = ExportedPerson{ID: res.ID, UpdatedAt: res.UpdatedAt, Data: data}
				done = append(done, ch)
				continue
			}
			p := live.byID[ch.Person]
			data, err := applyPersonChange(p.Data, ch)
			if err != nil {
				return done, fmt.Errorf("person %s: %w", ch.Person, err)
			}
			enc, header, err := encryptEntity(data, key)
			if err != nil {
				return done, fmt.Errorf("encrypt person %s: %w", ch.Person, err)
			}
			var res *models.EntityData
			res, err = c.Client.UpdateEntity(ctx, cgroupEntityType, p.ID, enc, header, p.UpdatedAt)
			if err != nil {
				var apiErr *api.ApiError
				if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict && attempt < peopleFixAttempts {
					stale = true
					break
				}
				return done, fmt.Errorf("update %s: %w", ch.Name, err)
			}
			live.byID[p.ID] = ExportedPerson{ID: p.ID, UpdatedAt: res.UpdatedAt, Data: data}
			done = append(done, ch)
		}
		if !stale {
			return done, nil
		}
	}
}

// fixAccount returns the given photos account, or the only one if none is given.
func (c *ClICtrl) fixAccount(email string) (string, error) {
	if email != "" {
		return email, nil
	}
	accounts, err := c.GetAccounts(context.Background())
	if err != nil {
		return "", err
	}
	var photos []model.Account
	for _, a := range accounts {
		if a.App == api.AppPhotos {
			photos = append(photos, a)
		}
	}
	switch len(photos) {
	case 0:
		return "", errors.New("no photos account found in the CLI; add it with `ente account add`")
	case 1:
		return photos[0].Email, nil
	default:
		return "", errors.New("several photos accounts found; choose one with --email")
	}
}

// FixPeople reads requests as JSON lines and answers each with one JSON line.
func (c *ClICtrl) FixPeople(email string, in io.Reader, out io.Writer, opts PeopleFixOptions) error {
	email, err := c.fixAccount(email)
	if err != nil {
		return err
	}
	base, account, secret, err := c.photosAccountContext(email)
	if err != nil {
		return err
	}
	key, err := c.cgroupKey(base, account, secret, false)
	if err != nil {
		return fmt.Errorf("load people key: %w", err)
	}
	live := &livePeople{byID: map[string]ExportedPerson{}}
	if err := c.syncPeople(base, key, live); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	if err := enc.Encode(peopleFixResponse{OK: true, Ready: true, DryRun: !opts.Write, People: len(live.byID)}); err != nil {
		return err
	}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, maxPeopleFixLineSz)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		var req peopleFixRequest
		res := peopleFixResponse{DryRun: !opts.Write}
		err := json.Unmarshal(lines.Bytes(), &req)
		if err == nil {
			ctx, cancel := context.WithTimeout(base, peopleFixTimeout)
			res.Changes, err = c.fixFaces(ctx, key, live, req, opts.Write)
			cancel()
		}
		res.ID, res.OK = req.ID, err == nil
		if err != nil {
			var conflict *fixConflictError
			res.Error, res.Conflict = err.Error(), errors.As(err, &conflict)
		}
		if err := enc.Encode(res); err != nil {
			return err
		}
	}
	return lines.Err()
}
