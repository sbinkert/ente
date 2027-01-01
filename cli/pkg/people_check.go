package pkg

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/ente/cli/internal"
	"github.com/ente/cli/pkg/model"
)

type PeopleCheckOptions struct {
	// FromFile analyses an existing `ente people export` file instead of
	// fetching the people from the server.
	FromFile string
	// Limit caps the files listed per unnamed person (0 = all).
	Limit int
}

type checkedPerson struct {
	ID     string
	Label  string
	Hidden bool
}

type unnamedPerson struct {
	Person  checkedPerson
	FileIDs []int64
	Faces   int
}

// sameFileDuplicate is a file in which one person has more than one face.
type sameFileDuplicate struct {
	Person  checkedPerson
	FileID  int64
	FaceIDs []string
}

// sharedFace is a face that is assigned to more than one person.
type sharedFace struct {
	FaceID string
	People []checkedPerson
}

type peopleReport struct {
	Unnamed      []unnamedPerson
	Duplicates   []sameFileDuplicate
	SharedFaces  []sharedFace
	InvalidFaces []string
}

// faceFileID extracts the file ID from a face ID ("<fileID>_<xMin>_<yMin>_<xMax>_<yMax>").
func faceFileID(faceID string) (int64, bool) {
	head, _, found := strings.Cut(faceID, "_")
	if !found {
		return 0, false
	}
	id, err := strconv.ParseInt(head, 10, 64)
	return id, err == nil
}

func analyzePeople(people []ExportedPerson) peopleReport {
	var r peopleReport
	owners := map[string][]checkedPerson{}

	for _, p := range people {
		s := summarize(p.Data)
		name := strings.TrimSpace(s.Name)
		cp := checkedPerson{ID: p.ID, Label: name, Hidden: s.IsHidden}
		if name == "" {
			cp.Label = "(unnamed " + p.ID + ")"
		}

		byFile := map[int64][]string{}
		seen := map[string]bool{}
		for _, c := range s.Assigned {
			for _, face := range c.Faces {
				if seen[face] {
					continue
				}
				seen[face] = true
				owners[face] = append(owners[face], cp)
				fileID, ok := faceFileID(face)
				if !ok {
					r.InvalidFaces = append(r.InvalidFaces, face)
					continue
				}
				byFile[fileID] = append(byFile[fileID], face)
			}
		}

		fileIDs := make([]int64, 0, len(byFile))
		for id := range byFile {
			fileIDs = append(fileIDs, id)
		}
		sort.Slice(fileIDs, func(i, j int) bool { return fileIDs[i] < fileIDs[j] })

		if name == "" {
			r.Unnamed = append(r.Unnamed, unnamedPerson{Person: cp, FileIDs: fileIDs, Faces: len(seen)})
		}
		for _, id := range fileIDs {
			if faces := byFile[id]; len(faces) > 1 {
				sort.Strings(faces)
				r.Duplicates = append(r.Duplicates, sameFileDuplicate{Person: cp, FileID: id, FaceIDs: faces})
			}
		}
	}

	for face, ps := range owners {
		if len(ps) > 1 {
			r.SharedFaces = append(r.SharedFaces, sharedFace{FaceID: face, People: ps})
		}
	}
	sort.Slice(r.SharedFaces, func(i, j int) bool { return r.SharedFaces[i].FaceID < r.SharedFaces[j].FaceID })
	sort.Strings(r.InvalidFaces)
	return r
}

// CheckPeople reports unnamed people and suspicious face assignments.
func (c *ClICtrl) CheckPeople(email string, opts PeopleCheckOptions) error {
	ctx, account, secret, err := c.photosAccountContext(email)
	if err != nil {
		return err
	}

	var people []ExportedPerson
	if opts.FromFile != "" {
		path, err := internal.ResolvePath(opts.FromFile)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		var export PeopleExport
		if err := json.Unmarshal(raw, &export); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		people = export.People
	} else {
		key, err := c.cgroupKey(ctx, account, secret, false)
		if err != nil {
			return err
		}
		if people, err = c.fetchPeople(ctx, key); err != nil {
			return err
		}
	}

	report := analyzePeople(people)
	files := c.loadFileLookup(ctx)
	if files == nil {
		fmt.Println("Note: no local file index for this account; run `ente export` once to see file names and albums.")
	}
	fmt.Printf("Checked %d people of %s\n\n", len(people), account.Email)
	printPeopleReport(report, files, opts.Limit)
	return nil
}

type fileInfo struct {
	Title  string
	Albums []string
}

// fileLookup maps file IDs to names and albums from the local `ente export`
// index. A nil lookup means the index is not available.
type fileLookup map[int64]fileInfo

func (f fileLookup) describe(id int64) string {
	if f == nil {
		return fmt.Sprintf("fileID %d", id)
	}
	info, ok := f[id]
	if !ok {
		return fmt.Sprintf("fileID %d (not in local index)", id)
	}
	s := fmt.Sprintf("%s (fileID %d)", info.Title, id)
	if len(info.Albums) > 0 {
		s += " in " + strings.Join(info.Albums, ", ")
	}
	return s
}

func (c *ClICtrl) loadFileLookup(ctx context.Context) fileLookup {
	files, err := c.getRemoteFiles(ctx)
	if err != nil || len(files) == 0 {
		return nil
	}
	lookup := make(fileLookup, len(files))
	for _, f := range files {
		lookup[f.ID] = fileInfo{Title: safeTitle(f)}
	}

	albums, err := c.getRemoteAlbums(ctx)
	if err != nil {
		return lookup
	}
	albumNames := map[int64]string{}
	for _, a := range albums {
		if !a.IsDeleted {
			albumNames[a.ID] = a.AlbumName
		}
	}
	entries, err := c.getRemoteAlbumEntries(ctx)
	if err != nil {
		return lookup
	}
	for _, e := range entries {
		name, ok := albumNames[e.AlbumID]
		info, known := lookup[e.FileID]
		if e.IsDeleted || !ok || !known {
			continue
		}
		info.Albums = append(info.Albums, name)
		lookup[e.FileID] = info
	}
	for id, info := range lookup {
		sort.Strings(info.Albums)
		lookup[id] = info
	}
	return lookup
}

func safeTitle(f model.RemoteFile) string {
	if v, ok := f.PublicMetadata["editedName"].(string); ok && v != "" {
		return v
	}
	if v, ok := f.Metadata["title"].(string); ok && v != "" {
		return v
	}
	return "(untitled)"
}

func (p checkedPerson) String() string {
	if p.Hidden {
		return p.Label + " [hidden]"
	}
	return p.Label
}

func printPeopleReport(r peopleReport, files fileLookup, limit int) {
	fmt.Printf("== People without a name: %d\n", len(r.Unnamed))
	for _, u := range r.Unnamed {
		fmt.Printf("  %s: %d faces in %d files\n", u.Person, u.Faces, len(u.FileIDs))
		for i, id := range u.FileIDs {
			if limit > 0 && i >= limit {
				fmt.Printf("    ... %d more (use --limit 0 to list all)\n", len(u.FileIDs)-limit)
				break
			}
			fmt.Printf("    %s\n", files.describe(id))
		}
	}

	fmt.Printf("\n== Same person on more than one face in a photo: %d\n", len(r.Duplicates))
	for _, d := range r.Duplicates {
		fmt.Printf("  %s: %s\n", d.Person, files.describe(d.FileID))
		fmt.Printf("    faces: %s\n", strings.Join(d.FaceIDs, ", "))
	}

	fmt.Printf("\n== Face assigned to more than one person: %d\n", len(r.SharedFaces))
	for _, s := range r.SharedFaces {
		names := make([]string, len(s.People))
		for i, p := range s.People {
			names[i] = p.String()
		}
		fileDesc := s.FaceID
		if id, ok := faceFileID(s.FaceID); ok {
			fileDesc = files.describe(id)
		}
		fmt.Printf("  %s: %s\n    face: %s\n", strings.Join(names, ", "), fileDesc, s.FaceID)
	}

	if len(r.InvalidFaces) > 0 {
		fmt.Printf("\n== Face IDs that could not be parsed: %d\n", len(r.InvalidFaces))
		for _, f := range r.InvalidFaces {
			fmt.Printf("  %s\n", f)
		}
	}
}
