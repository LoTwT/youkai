package record

import (
	"bytes"
	"fmt"
	"testing"
	"time"
)

func syntheticEvidencePNG(seed int) []byte {
	// Representative ~3 KiB evidence payload (size of a typical cropped text line PNG).
	var buf bytes.Buffer
	buf.Grow(3072)
	for buf.Len() < 3072 {
		fmt.Fprintf(&buf, "png-evidence-payload-%06d-", seed+buf.Len())
	}
	return buf.Bytes()[:3072]
}

func BenchmarkWriteAndCheckpoint256ItemsLoose(b *testing.B) {
	const itemCount = 256
	const cropsPerItem = 7
	const checkpointEvery = 32
	payload := syntheticEvidencePNG(1)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		root := b.TempDir()
		store, err := Open(root)
		if err != nil {
			b.Fatal(err)
		}
		recordID := "bench-loose"
		if err := store.CreateRecord(recordID); err != nil {
			b.Fatal(err)
		}
		shell := SessionShell{
			SessionID: recordID,
			Game:      "zzz",
			Entity:    "drive-disc",
			Client:    ClientWindowsLocal,
			Locale:    "zh-CN",
			Scope:     []byte(`{"positions":[1,2,3,4,5,6]}`),
			StartedAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
			Coverage:  Coverage{Status: CoverageUnknown},
		}
		items := make([]ItemRecord, 0, itemCount)
		evidence := make([]EvidenceFile, 0, itemCount*cropsPerItem)

		for seq := 1; seq <= itemCount; seq++ {
			inputs := make([]EvidenceWrite, cropsPerItem)
			ids := make([]string, cropsPerItem)
			for c := 0; c < cropsPerItem; c++ {
				id := fmt.Sprintf("%06d-line%d", seq, c)
				ids[c] = id
				inputs[c] = EvidenceWrite{ID: id, PNG: payload}
			}
			results := store.WriteEvidenceBatch(recordID, inputs)
			for _, res := range results {
				if res.Err != nil {
					b.Fatalf("WriteEvidenceBatch: %v", res.Err)
				}
				evidence = append(evidence, res.File)
			}
			items = append(items, ItemRecord{
				Sequence:    int64(seq),
				Status:      StatusProduced,
				Quality:     QualityAutoAccepted,
				EvidenceIDs: ids,
				Data:        []byte(`{"lines":[],"structured":{"validation":{"status":"passed"}}}`),
			})
			shell.CapturedCount = int64(seq)
			if seq%checkpointEvery == 0 || seq == itemCount {
				if _, err := store.SaveCheckpoint(recordID, Checkpoint{
					Session:  shell,
					Items:    items,
					Evidence: evidence,
				}); err != nil {
					b.Fatalf("SaveCheckpoint: %v", err)
				}
			}
		}
	}
}

func BenchmarkLoad256ItemsLoose(b *testing.B) {
	const itemCount = 256
	const cropsPerItem = 7
	payload := syntheticEvidencePNG(2)
	root := b.TempDir()
	store, err := Open(root)
	if err != nil {
		b.Fatal(err)
	}
	recordID := "bench-load-loose"
	if err := store.CreateRecord(recordID); err != nil {
		b.Fatal(err)
	}
	shell := SessionShell{
		SessionID: recordID,
		Game:      "zzz",
		Entity:    "drive-disc",
		Client:    ClientWindowsLocal,
		Locale:    "zh-CN",
		Scope:     []byte(`{"positions":[1,2,3,4,5,6]}`),
		StartedAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		Coverage:  Coverage{Status: CoverageComplete},
	}
	items := make([]ItemRecord, 0, itemCount)
	evidence := make([]EvidenceFile, 0, itemCount*cropsPerItem)
	for seq := 1; seq <= itemCount; seq++ {
		inputs := make([]EvidenceWrite, cropsPerItem)
		ids := make([]string, cropsPerItem)
		for c := 0; c < cropsPerItem; c++ {
			id := fmt.Sprintf("%06d-line%d", seq, c)
			ids[c] = id
			inputs[c] = EvidenceWrite{ID: id, PNG: payload}
		}
		for _, res := range store.WriteEvidenceBatch(recordID, inputs) {
			if res.Err != nil {
				b.Fatalf("WriteEvidenceBatch: %v", res.Err)
			}
			evidence = append(evidence, res.File)
		}
		items = append(items, ItemRecord{
			Sequence:    int64(seq),
			Status:      StatusProduced,
			Quality:     QualityAutoAccepted,
			EvidenceIDs: ids,
			Data:        []byte(`{"lines":[],"structured":{"validation":{"status":"passed"}}}`),
		})
	}
	shell.CapturedCount = itemCount
	if _, err := store.SaveCheckpoint(recordID, Checkpoint{
		Session:  shell,
		Items:    items,
		Evidence: evidence,
	}); err != nil {
		b.Fatalf("SaveCheckpoint: %v", err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fresh, err := Open(root)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := fresh.Load(recordID); err != nil {
			b.Fatalf("Load: %v", err)
		}
	}
}

func BenchmarkWriteAndCheckpoint256ItemsPack(b *testing.B) {
	const itemCount = 256
	const cropsPerItem = 7
	const checkpointEvery = 32
	payload := syntheticEvidencePNG(1)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		root := b.TempDir()
		store, err := Open(root)
		if err != nil {
			b.Fatal(err)
		}
		recordID := "bench-pack"
		if err := store.CreateRecord(recordID); err != nil {
			b.Fatal(err)
		}
		shell := SessionShell{
			SessionID: recordID,
			Game:      "zzz",
			Entity:    "drive-disc",
			Client:    ClientWindowsLocal,
			Locale:    "zh-CN",
			Scope:     []byte(`{"positions":[1,2,3,4,5,6]}`),
			StartedAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
			Coverage:  Coverage{Status: CoverageUnknown},
		}
		items := make([]ItemRecord, 0, itemCount)
		evidence := make([]EvidenceFile, 0, itemCount*cropsPerItem)

		for seq := 1; seq <= itemCount; seq++ {
			inputs := make([]EvidenceWrite, cropsPerItem)
			ids := make([]string, cropsPerItem)
			for c := 0; c < cropsPerItem; c++ {
				id := fmt.Sprintf("%06d-line%d", seq, c)
				ids[c] = id
				inputs[c] = EvidenceWrite{ID: id, PNG: payload}
			}
			results := store.WriteEvidencePackBatch(recordID, inputs)
			for _, res := range results {
				if res.Err != nil {
					b.Fatalf("WriteEvidencePackBatch: %v", res.Err)
				}
				evidence = append(evidence, res.File)
			}
			items = append(items, ItemRecord{
				Sequence:    int64(seq),
				Status:      StatusProduced,
				Quality:     QualityAutoAccepted,
				EvidenceIDs: ids,
				Data:        []byte(`{"lines":[],"structured":{"validation":{"status":"passed"}}}`),
			})
			shell.CapturedCount = int64(seq)
			if seq%checkpointEvery == 0 || seq == itemCount {
				if _, err := store.SaveCheckpoint(recordID, Checkpoint{
					Session:  shell,
					Items:    items,
					Evidence: evidence,
				}); err != nil {
					b.Fatalf("SaveCheckpoint: %v", err)
				}
			}
		}
	}
}

func BenchmarkLoad256ItemsPack(b *testing.B) {
	const itemCount = 256
	const cropsPerItem = 7
	payload := syntheticEvidencePNG(2)
	root := b.TempDir()
	store, err := Open(root)
	if err != nil {
		b.Fatal(err)
	}
	recordID := "bench-load-pack"
	if err := store.CreateRecord(recordID); err != nil {
		b.Fatal(err)
	}
	shell := SessionShell{
		SessionID: recordID,
		Game:      "zzz",
		Entity:    "drive-disc",
		Client:    ClientWindowsLocal,
		Locale:    "zh-CN",
		Scope:     []byte(`{"positions":[1,2,3,4,5,6]}`),
		StartedAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		Coverage:  Coverage{Status: CoverageComplete},
	}
	items := make([]ItemRecord, 0, itemCount)
	evidence := make([]EvidenceFile, 0, itemCount*cropsPerItem)
	for seq := 1; seq <= itemCount; seq++ {
		inputs := make([]EvidenceWrite, cropsPerItem)
		ids := make([]string, cropsPerItem)
		for c := 0; c < cropsPerItem; c++ {
			id := fmt.Sprintf("%06d-line%d", seq, c)
			ids[c] = id
			inputs[c] = EvidenceWrite{ID: id, PNG: payload}
		}
		for _, res := range store.WriteEvidencePackBatch(recordID, inputs) {
			if res.Err != nil {
				b.Fatalf("WriteEvidencePackBatch: %v", res.Err)
			}
			evidence = append(evidence, res.File)
		}
		items = append(items, ItemRecord{
			Sequence:    int64(seq),
			Status:      StatusProduced,
			Quality:     QualityAutoAccepted,
			EvidenceIDs: ids,
			Data:        []byte(`{"lines":[],"structured":{"validation":{"status":"passed"}}}`),
		})
	}
	shell.CapturedCount = itemCount
	if _, err := store.SaveCheckpoint(recordID, Checkpoint{
		Session:  shell,
		Items:    items,
		Evidence: evidence,
	}); err != nil {
		b.Fatalf("SaveCheckpoint: %v", err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fresh, err := Open(root)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := fresh.Load(recordID); err != nil {
			b.Fatalf("Load: %v", err)
		}
	}
}
