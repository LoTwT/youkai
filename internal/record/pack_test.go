package record

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestEvidencePackWriteLoadReadAndCleanup(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	id := newRecord(t, store)

	inputs := []EvidenceWrite{
		{ID: "000001-line0", PNG: []byte("fake-png-line-0-content")},
		{ID: "000001-line1", PNG: []byte("fake-png-line-1-longer-content")},
		{ID: "000001-line0", PNG: []byte("duplicate-id")},
		{ID: "empty"},
	}
	results := store.WriteEvidencePackBatch(id, inputs)
	if len(results) != len(inputs) {
		t.Fatalf("got %d results, want %d", len(results), len(inputs))
	}
	if results[0].Err != nil || results[1].Err != nil {
		t.Fatalf("valid entries failed: %+v", results[:2])
	}
	if !errors.Is(results[2].Err, ErrEvidenceExists) {
		t.Fatalf("duplicate entry err = %v, want ErrEvidenceExists", results[2].Err)
	}
	if results[2].File.Pack != DefaultEvidencePack || results[2].File.Offset != results[0].File.Offset {
		t.Fatalf("intra-batch duplicate lost pack location: %+v, want offset %d", results[2].File, results[0].File.Offset)
	}
	if results[3].Err == nil {
		t.Fatal("empty entry unexpectedly succeeded")
	}
	if results[0].File.Pack != DefaultEvidencePack || results[1].File.Pack != DefaultEvidencePack {
		t.Fatalf("expected pack name %q, got %+v", DefaultEvidencePack, results[:2])
	}
	if results[1].File.Offset <= results[0].File.Offset {
		t.Fatalf("expected strictly increasing offsets, got %d then %d", results[0].File.Offset, results[1].File.Offset)
	}

	shell := testShell()
	shell.SessionID = id
	shell.CapturedCount = 1
	cp := Checkpoint{
		Session: shell,
		Items: []ItemRecord{{
			Sequence:    1,
			Status:      StatusProduced,
			Quality:     QualityAutoAccepted,
			EvidenceIDs: []string{"000001-line0", "000001-line1"},
		}},
		Evidence: []EvidenceFile{results[0].File, results[1].File},
	}
	if _, err := store.SaveCheckpoint(id, cp); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	// Usage / ListRecords must report packed screenshot count (2), not file count (1).
	usage, err := store.Usage(id)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage.EvidenceFiles != 2 {
		t.Fatalf("Usage.EvidenceFiles = %d, want 2", usage.EvidenceFiles)
	}

	// Fresh store must verify and load packed evidence cleanly.
	fresh, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := fresh.Load(id)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(rec.Checkpoint.Evidence) != 2 {
		t.Fatalf("loaded %d evidence entries, want 2", len(rec.Checkpoint.Evidence))
	}
	if _, err := fresh.LoadLatest(context.Background(), id); err != nil {
		t.Fatalf("LoadLatest: %v", err)
	}

	// ReadEvidence must serve packed bytes without loose PNG files.
	for i := 0; i < 2; i++ {
		got, err := ReadEvidence(root, id, inputs[i].ID)
		if err != nil {
			t.Fatalf("ReadEvidence(%s): %v", inputs[i].ID, err)
		}
		if !bytes.Equal(got, inputs[i].PNG) {
			t.Fatalf("ReadEvidence(%s) = %q, want %q", inputs[i].ID, got, inputs[i].PNG)
		}
	}

	// Duplicate ID after restart must still be rejected AND return its Pack/Offset.
	dup := fresh.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000001-line0", PNG: inputs[0].PNG}})
	if !errors.Is(dup[0].Err, ErrEvidenceExists) {
		t.Fatalf("post-restart duplicate err = %v, want ErrEvidenceExists", dup[0].Err)
	}
	if dup[0].File.Pack != DefaultEvidencePack || dup[0].File.Offset != results[0].File.Offset {
		t.Fatalf("post-restart duplicate file = %+v, want pack=%q offset=%d", dup[0].File, DefaultEvidencePack, results[0].File.Offset)
	}

	// DeleteEvidence must remove the pack file cleanly, report 2 screenshots removed,
	// invalidate the pack reader cache, and strip checkpoint refs.
	removed, err := fresh.DeleteEvidence(id)
	if err != nil {
		t.Fatalf("DeleteEvidence: %v", err)
	}
	if removed.EvidenceFiles != 2 || removed.RemovedFiles != 2 {
		t.Fatalf("EvidenceFiles/RemovedFiles = %d/%d, want 2/2", removed.EvidenceFiles, removed.RemovedFiles)
	}
	packPath := filepath.Join(root, "sessions", id, "evidence", DefaultEvidencePack)
	if _, err := os.Stat(packPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pack file still exists after DeleteEvidence: %v", err)
	}
	if _, err := ReadEvidence(root, id, inputs[0].ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadEvidence after DeleteEvidence = %v, want ErrNotExist", err)
	}
	reloaded, err := fresh.Load(id)
	if err != nil {
		t.Fatalf("Load after DeleteEvidence: %v", err)
	}
	if len(reloaded.Checkpoint.Evidence) != 0 {
		t.Fatalf("expected 0 evidence entries after DeleteEvidence, got %d", len(reloaded.Checkpoint.Evidence))
	}
}

func TestEvidencePackDetectsCorruptionAndTruncation(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	id := newRecord(t, store)

	payload := []byte("0123456789abcdef-exact-evidence-bytes")
	res := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000001-line0", PNG: payload}})
	if res[0].Err != nil {
		t.Fatalf("WriteEvidencePackBatch: %v", res[0].Err)
	}
	shell := testShell()
	shell.SessionID = id
	shell.CapturedCount = 1
	if _, err := store.SaveCheckpoint(id, Checkpoint{
		Session: shell,
		Items: []ItemRecord{{
			Sequence:    1,
			Status:      StatusProduced,
			Quality:     QualityAutoAccepted,
			EvidenceIDs: []string{"000001-line0"},
		}},
		Evidence: []EvidenceFile{res[0].File},
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	// Flip one payload byte inside evidence.pack: Load must reject the generation.
	packPath := filepath.Join(root, "sessions", id, "evidence", DefaultEvidencePack)
	raw, err := os.ReadFile(packPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), raw...)
	tampered[res[0].File.Offset] ^= 0xff
	if err := os.WriteFile(packPath, tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	fresh, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Load(id); !errors.Is(err, ErrNoValidCheckpoint) {
		t.Fatalf("Load corrupted pack = %v, want ErrNoValidCheckpoint", err)
	}

	// Truncate the pack file: SaveCheckpoint must also reject it immediately.
	if err := os.WriteFile(packPath, raw[:res[0].File.Offset+2], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveCheckpoint(id, Checkpoint{
		Session: shell,
		Items: []ItemRecord{{
			Sequence:    1,
			Status:      StatusProduced,
			Quality:     QualityAutoAccepted,
			EvidenceIDs: []string{"000001-line0"},
		}},
		Evidence: []EvidenceFile{res[0].File},
	}); err == nil {
		t.Fatal("SaveCheckpoint succeeded on truncated pack")
	}
}

func TestEvidencePackRecoversPartialTrailingFrameBeforeAppend(t *testing.T) {
	for _, tc := range []struct {
		name      string
		appendBad func(id string, payload []byte) []byte
	}{
		{
			name: "truncated-header",
			appendBad: func(string, []byte) []byte {
				return []byte("YKE")
			},
		},
		{
			name: "truncated-payload",
			appendBad: func(id string, payload []byte) []byte {
				var hdr [packHeaderFixedLen]byte
				copy(hdr[0:4], packMagic)
				binary.LittleEndian.PutUint16(hdr[4:6], uint16(len(id)))
				binary.LittleEndian.PutUint32(hdr[6:10], uint32(len(payload)))
				buf := append([]byte(nil), hdr[:]...)
				buf = append(buf, id...)
				// Write only half of the declared payload so Seek past EOF would have missed it.
				return append(buf, payload[:len(payload)/2]...)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			store, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			id := newRecord(t, store)

			p1 := []byte("first-committed-png-payload")
			r1 := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000001-line0", PNG: p1}})
			if r1[0].Err != nil {
				t.Fatalf("first batch: %v", r1[0].Err)
			}

			// Simulate a crash leaving an uncommitted partial trailing frame.
			packPath := filepath.Join(root, "sessions", id, "evidence", DefaultEvidencePack)
			f, err := os.OpenFile(packPath, os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			p2 := []byte("second-retried-png-payload-complete")
			if _, err := f.Write(tc.appendBad("000002-line0", p2)); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}

			// A fresh store must ignore the incomplete tail, truncate it cleanly,
			// allow writing "000002-line0" without ErrEvidenceExists, and keep
			// both frames readable via ReadEvidence and verifiable via Load.
			fresh, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			r2 := fresh.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000002-line0", PNG: p2}})
			if r2[0].Err != nil {
				t.Fatalf("retried batch after %s failed: %v", tc.name, r2[0].Err)
			}

			shell := testShell()
			shell.SessionID = id
			shell.CapturedCount = 1
			if _, err := fresh.SaveCheckpoint(id, Checkpoint{
				Session: shell,
				Items: []ItemRecord{{
					Sequence:    1,
					Status:      StatusProduced,
					Quality:     QualityAutoAccepted,
					EvidenceIDs: []string{"000001-line0", "000002-line0"},
				}},
				Evidence: []EvidenceFile{r1[0].File, r2[0].File},
			}); err != nil {
				t.Fatalf("SaveCheckpoint: %v", err)
			}
			if _, err := fresh.Load(id); err != nil {
				t.Fatalf("Load: %v", err)
			}
			for _, want := range []struct {
				evID string
				data []byte
			}{{"000001-line0", p1}, {"000002-line0", p2}} {
				got, err := ReadEvidence(root, id, want.evID)
				if err != nil {
					t.Fatalf("ReadEvidence(%s): %v", want.evID, err)
				}
				if !bytes.Equal(got, want.data) {
					t.Fatalf("ReadEvidence(%s) mismatch", want.evID)
				}
			}
		})
	}
}

type shortWritePackFS struct {
	osFS
	failOnce atomic.Bool
}

type shortWriteFile struct {
	*os.File
	failOnce *atomic.Bool
}

func (f *shortWriteFile) Write(p []byte) (int, error) {
	if f.failOnce.CompareAndSwap(true, false) {
		n := len(p) / 2
		if n == 0 {
			n = 1
		}
		written, _ := f.File.Write(p[:n])
		return written, errors.New("simulated short write / disk full")
	}
	return f.File.Write(p)
}

func (fsys *shortWritePackFS) OpenFile(path string, flag int, perm fs.FileMode) (File, error) {
	f, err := os.OpenFile(path, flag, perm)
	if err != nil {
		return nil, err
	}
	if filepath.Base(path) == DefaultEvidencePack && flag&os.O_APPEND != 0 {
		return &shortWriteFile{File: f, failOnce: &fsys.failOnce}, nil
	}
	return f, nil
}

func TestEvidencePackRollsBackShortWriteAndContinuesCleanly(t *testing.T) {
	root := t.TempDir()
	fsys := &shortWritePackFS{}
	store, err := newStore(root, fsys)
	if err != nil {
		t.Fatal(err)
	}
	id := newRecord(t, store)

	p1 := []byte("batch-one-payload")
	r1 := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000001-line0", PNG: p1}})
	if r1[0].Err != nil {
		t.Fatalf("first batch: %v", r1[0].Err)
	}

	fsys.failOnce.Store(true)
	p2 := []byte("batch-two-payload-after-short-write")
	r2Fail := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000002-line0", PNG: p2}})
	if r2Fail[0].Err == nil {
		t.Fatal("expected simulated short write to fail")
	}

	// Retry must succeed cleanly without corrupting the pack stream.
	r2 := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000002-line0", PNG: p2}})
	if r2[0].Err != nil {
		t.Fatalf("retry after short write failed: %v", r2[0].Err)
	}
	for _, want := range []struct {
		evID string
		data []byte
	}{{"000001-line0", p1}, {"000002-line0", p2}} {
		got, err := ReadEvidence(root, id, want.evID)
		if err != nil {
			t.Fatalf("ReadEvidence(%s): %v", want.evID, err)
		}
		if !bytes.Equal(got, want.data) {
			t.Fatalf("ReadEvidence(%s) mismatch", want.evID)
		}
	}
}

func TestReadEvidenceSupportsSecondaryPackFile(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	id := newRecord(t, store)

	payload := []byte("secondary-pack-png-bytes")
	res := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000001-line0", PNG: payload}})
	if res[0].Err != nil {
		t.Fatalf("WriteEvidencePackBatch: %v", res[0].Err)
	}
	// Rename evidence.pack to evidence-2.pack to verify ReadEvidence discovers non-default packs.
	evDir := filepath.Join(root, "sessions", id, "evidence")
	if err := os.Rename(filepath.Join(evDir, DefaultEvidencePack), filepath.Join(evDir, "evidence-2.pack")); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEvidence(root, id, "000001-line0")
	if err != nil {
		t.Fatalf("ReadEvidence from secondary pack: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("ReadEvidence = %q, want %q", got, payload)
	}
}

type streamOnlyFS struct {
	osFS
	openCount atomic.Int32
}

type streamOnlyFile struct {
	f         *os.File
	openCount *atomic.Int32
	closed    atomic.Bool
}

func (s *streamOnlyFile) Read(p []byte) (int, error)  { return s.f.Read(p) }
func (s *streamOnlyFile) Write(p []byte) (int, error) { return s.f.Write(p) }
func (s *streamOnlyFile) Sync() error                 { return s.f.Sync() }
func (s *streamOnlyFile) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		s.openCount.Add(-1)
	}
	return s.f.Close()
}

func (fsys *streamOnlyFS) OpenFile(path string, flag int, perm fs.FileMode) (File, error) {
	f, err := os.OpenFile(path, flag, perm)
	if err != nil {
		return nil, err
	}
	fsys.openCount.Add(1)
	return &streamOnlyFile{f: f, openCount: &fsys.openCount}, nil
}

func TestVerifyPackedSequentialClosesReopenedHandles(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	id := newRecord(t, store)

	payload := []byte("overlapping-sequential-verify-payload")
	res := store.WriteEvidencePackBatch(id, []EvidenceWrite{{ID: "000001-line0", PNG: payload}})
	if res[0].Err != nil {
		t.Fatalf("WriteEvidencePackBatch: %v", res[0].Err)
	}
	// Reference the exact same span twice under two IDs to force the overlap-reopen path.
	ev1 := res[0].File
	ev2 := res[0].File
	ev2.ID = "000001-line1"

	streamFS := &streamOnlyFS{}
	streamStore, err := newStore(root, streamFS)
	if err != nil {
		t.Fatal(err)
	}
	if err := streamStore.verifyPackedEvidenceContext(context.Background(), id, DefaultEvidencePack, []EvidenceFile{ev1, ev2}); err != nil {
		t.Fatalf("verifyPackedEvidenceContext: %v", err)
	}
	if open := streamFS.openCount.Load(); open != 0 {
		t.Fatalf("leaked %d open file handles in verifyPackedSequential", open)
	}
	// Ensure streamOnlyFile genuinely lacks io.ReaderAt so sequential path ran.
	var f File = &streamOnlyFile{}
	if _, ok := f.(io.ReaderAt); ok {
		t.Fatal("streamOnlyFile must not implement io.ReaderAt")
	}
}
