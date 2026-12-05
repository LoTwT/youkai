package record

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultEvidencePack is the append-only container storing cropped evidence
// images below sessions/<record-id>/evidence/. Packing per-scan crops into
// one file eliminates thousands of individual file creates and flushes on
// Windows NTFS while remaining backwards-compatible with loose <id>.png files.
const DefaultEvidencePack = "evidence.pack"

const (
	packMagic          = "YKEP"
	packHeaderFixedLen = 10 // 4B magic + 2B idLen + 4B dataLen
)

func validPackName(name string) bool {
	if !strings.HasSuffix(name, ".pack") {
		return false
	}
	base := strings.TrimSuffix(name, ".pack")
	return validID(base)
}

func (s *Store) evidencePackPath(recordID, packName string) string {
	return filepath.Join(s.evidenceDir(recordID), packName)
}

func (s *Store) evidenceFilePath(recordID string, ev EvidenceFile) string {
	if ev.Pack != "" {
		return s.evidencePackPath(recordID, ev.Pack)
	}
	return s.evidencePath(recordID, ev.ID)
}

type packSpan struct {
	offset int64
	length int64
}

// WriteEvidencePackBatch appends one observation's evidence images into the
// record's append-only pack file in a single contiguous write under s.mu.
// Duplicate or invalid inputs are rejected individually without failing the
// valid entries in the same batch.
func (s *Store) WriteEvidencePackBatch(recordID string, inputs []EvidenceWrite) []EvidenceWriteResult {
	results := make([]EvidenceWriteResult, len(inputs))
	if len(inputs) == 0 {
		return results
	}
	if err := checkID("record", recordID); err != nil {
		for i := range results {
			results[i].Err = err
		}
		return results
	}
	// Precompute SHA-256 digests outside the store mutex so hashing can run
	// concurrently with checkpoint reads or other records.
	type prepared struct {
		idx    int
		id     string
		png    []byte
		shaHex string
	}
	valid := make([]prepared, 0, len(inputs))
	for i, input := range inputs {
		if err := input.validate(); err != nil {
			results[i].Err = err
			continue
		}
		if len(input.ID) > math.MaxUint16 {
			results[i].Err = fmt.Errorf("evidence %q: id exceeds pack limit", input.ID)
			continue
		}
		if len(input.PNG) > math.MaxUint32 {
			results[i].Err = fmt.Errorf("evidence %q: payload exceeds pack limit", input.ID)
			continue
		}
		sum := sha256.Sum256(input.PNG)
		valid = append(valid, prepared{
			idx:    i,
			id:     input.ID,
			png:    input.PNG,
			shaHex: hex.EncodeToString(sum[:]),
		})
	}
	if len(valid) == 0 {
		return results
	}

	defer s.lockStorageTiming("evidence-pack-batch", len(valid))()
	if err := s.ensureRecord(recordID); err != nil {
		for _, p := range valid {
			results[p.idx].Err = err
		}
		return results
	}
	state := s.state(recordID)
	if !state.packLoaded {
		if err := s.loadPackStateLocked(recordID, state); err != nil {
			for _, p := range valid {
				results[p.idx].Err = err
			}
			return results
		}
	}

	// Filter duplicates against both previously packed IDs and earlier items
	// in this batch, and measure the exact contiguous payload size.
	type batchDup struct {
		resIdx   int
		firstIdx int
	}
	batchSeen := make(map[string]int, len(valid))
	var batchDups []batchDup
	toWrite := make([]prepared, 0, len(valid))
	totalBytes := 0
	for _, p := range valid {
		if span, exists := state.packedIDs[p.id]; exists {
			state.pendingPacks[DefaultEvidencePack] = struct{}{}
			results[p.idx].File = EvidenceFile{
				ID:         p.id,
				ByteLength: span.length,
				Pack:       DefaultEvidencePack,
				Offset:     span.offset,
			}
			results[p.idx].Err = fmt.Errorf("evidence %q of %q: %w", p.id, recordID, ErrEvidenceExists)
			continue
		}
		if firstIdx, dup := batchSeen[p.id]; dup {
			batchDups = append(batchDups, batchDup{resIdx: p.idx, firstIdx: firstIdx})
			results[p.idx].Err = fmt.Errorf("evidence %q of %q: %w", p.id, recordID, ErrEvidenceExists)
			continue
		}
		batchSeen[p.id] = len(toWrite)
		toWrite = append(toWrite, p)
		totalBytes += packHeaderFixedLen + len(p.id) + len(p.png)
	}
	if len(toWrite) == 0 {
		return results
	}

	buf := make([]byte, 0, totalBytes)
	baseOffset := state.packSize
	dataOffsets := make([]int64, len(toWrite))
	for i, p := range toWrite {
		var hdr [packHeaderFixedLen]byte
		copy(hdr[0:4], packMagic)
		binary.LittleEndian.PutUint16(hdr[4:6], uint16(len(p.id)))
		binary.LittleEndian.PutUint32(hdr[6:10], uint32(len(p.png)))
		buf = append(buf, hdr[:]...)
		buf = append(buf, p.id...)
		dataOffsets[i] = baseOffset + int64(len(buf))
		buf = append(buf, p.png...)
	}

	packPath := s.evidencePackPath(recordID, DefaultEvidencePack)
	file, err := s.fs.OpenFile(packPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		for _, p := range toWrite {
			results[p.idx].Err = fmt.Errorf("record: open evidence pack of %q: %w", recordID, err)
		}
		return results
	}
	if err := writeAll(file, buf); err != nil {
		// Roll back any partially written bytes so later appends never land
		// after an incomplete frame and corrupt the pack stream.
		if tr, ok := file.(interface{ Truncate(int64) error }); ok {
			_ = tr.Truncate(baseOffset)
		}
		_ = file.Close()
		invalidatePackReaderCache(packPath)
		state.packLoaded = false
		for _, p := range toWrite {
			results[p.idx].Err = fmt.Errorf("record: write evidence %q of %q: %w", p.id, recordID, err)
		}
		return results
	}
	if err := file.Close(); err != nil {
		invalidatePackReaderCache(packPath)
		state.packLoaded = false
		for _, p := range toWrite {
			results[p.idx].Err = fmt.Errorf("record: write evidence %q of %q: close: %w", p.id, recordID, err)
		}
		return results
	}

	state.packSize = baseOffset + int64(len(buf))
	for i, p := range toWrite {
		span := packSpan{offset: dataOffsets[i], length: int64(len(p.png))}
		state.packedIDs[p.id] = span
		results[p.idx].File = EvidenceFile{
			ID:         p.id,
			ByteLength: span.length,
			SHA256:     p.shaHex,
			Pack:       DefaultEvidencePack,
			Offset:     span.offset,
		}
	}
	for _, dup := range batchDups {
		first := toWrite[dup.firstIdx]
		results[dup.resIdx].File = EvidenceFile{
			ID:         first.id,
			ByteLength: int64(len(first.png)),
			Pack:       DefaultEvidencePack,
			Offset:     dataOffsets[dup.firstIdx],
		}
	}
	state.pendingPacks[DefaultEvidencePack] = struct{}{}
	return results
}

func (s *Store) loadPackStateLocked(recordID string, state *recordState) error {
	packPath := s.evidencePackPath(recordID, DefaultEvidencePack)
	info, err := s.fs.Stat(packPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			state.packLoaded = true
			state.packSize = 0
			clear(state.packedIDs)
			return nil
		}
		return fmt.Errorf("record: stat evidence pack of %q: %w", recordID, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("record: evidence pack of %q is not a regular file", recordID)
	}
	file, err := s.fs.OpenFile(packPath, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("record: open evidence pack of %q: %w", recordID, err)
	}
	spans, validEnd, scanErr := scanPackIndex(file, info.Size())
	closeErr := file.Close()
	if scanErr != nil {
		return fmt.Errorf("record: scan evidence pack of %q: %w", recordID, scanErr)
	}
	if closeErr != nil {
		return fmt.Errorf("record: close evidence pack of %q: %w", recordID, closeErr)
	}
	if validEnd < info.Size() {
		// Reclaim an uncommitted partial trailing frame left by a crash or
		// short write before any new append lands after it.
		if err := s.truncatePackLocked(packPath, validEnd); err != nil {
			return fmt.Errorf("record: truncate partial tail of evidence pack of %q: %w", recordID, err)
		}
		invalidatePackReaderCache(packPath)
	}
	clear(state.packedIDs)
	for id, span := range spans {
		state.packedIDs[id] = span
	}
	state.packSize = validEnd
	state.packLoaded = true
	return nil
}

func (s *Store) truncatePackLocked(packPath string, size int64) error {
	file, err := s.fs.OpenFile(packPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	tr, ok := file.(interface{ Truncate(int64) error })
	if !ok {
		_ = file.Close()
		return errors.New("filesystem handle does not support Truncate")
	}
	if err := tr.Truncate(size); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// scanPackIndex scans complete pack frames up to fileSize (or EOF when
// fileSize < 0) and returns the indexed spans along with the byte offset of
// the end of the last complete frame. A partial trailing frame is ignored and
// excluded from validEnd so callers never treat truncated payloads as indexed.
func scanPackIndex(r io.Reader, fileSize int64) (map[string]packSpan, int64, error) {
	spans := make(map[string]packSpan)
	seeker, canSeek := r.(io.Seeker)
	var pos int64
	var validEnd int64
	var hdr [packHeaderFixedLen]byte
	for {
		_, err := io.ReadFull(r, hdr[:])
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return spans, validEnd, nil
		}
		if err != nil {
			return nil, 0, err
		}
		if string(hdr[0:4]) != packMagic {
			return nil, 0, fmt.Errorf("corrupt pack header at offset %d", pos)
		}
		idLen := int(binary.LittleEndian.Uint16(hdr[4:6]))
		dataLen := int64(binary.LittleEndian.Uint32(hdr[6:10]))
		if idLen == 0 || dataLen == 0 {
			return nil, 0, fmt.Errorf("empty pack entry at offset %d", pos)
		}
		idBuf := make([]byte, idLen)
		if _, err := io.ReadFull(r, idBuf); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return spans, validEnd, nil
			}
			return nil, 0, err
		}
		dataOffset := pos + packHeaderFixedLen + int64(idLen)
		if fileSize >= 0 && (dataOffset > fileSize || dataLen > fileSize-dataOffset) {
			// Payload extends past the actual file end: treat as a partial
			// trailing frame instead of seeking past EOF.
			return spans, validEnd, nil
		}
		if canSeek && fileSize >= 0 {
			nextPos, err := seeker.Seek(dataLen, io.SeekCurrent)
			if err != nil {
				return nil, 0, err
			}
			if nextPos != dataOffset+dataLen || nextPos > fileSize {
				return spans, validEnd, nil
			}
			pos = nextPos
		} else {
			n, err := io.CopyN(io.Discard, r, dataLen)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					return spans, validEnd, nil
				}
				return nil, 0, err
			}
			pos = dataOffset + n
		}
		spans[string(idBuf)] = packSpan{offset: dataOffset, length: dataLen}
		validEnd = pos
	}
}

type cachedPackIndex struct {
	size    int64
	modTime time.Time
	spans   map[string]packSpan
}

var packReaderCache struct {
	mu      sync.Mutex
	entries map[string]cachedPackIndex
}

const maxCachedPackIndexes = 64

func invalidatePackReaderCache(pathOrDir string) {
	if pathOrDir == "" {
		return
	}
	clean := filepath.Clean(pathOrDir)
	prefix := clean + string(filepath.Separator)
	packReaderCache.mu.Lock()
	for k := range packReaderCache.entries {
		if k == clean || strings.HasPrefix(k, prefix) {
			delete(packReaderCache.entries, k)
		}
	}
	packReaderCache.mu.Unlock()
}

// ReadEvidence reads one evidence image from a data root, checking loose
// evidence/<id>.png first for backwards compatibility and falling back to
// packed evidence containers under evidence/*.pack.
func ReadEvidence(root, recordID, evidenceID string) ([]byte, error) {
	if root == "" {
		return nil, errors.New("record: read evidence: data root is empty")
	}
	if err := checkID("record", recordID); err != nil {
		return nil, err
	}
	if err := checkID("evidence", evidenceID); err != nil {
		return nil, err
	}
	loosePath := EvidencePath(root, recordID, evidenceID)
	data, err := os.ReadFile(loosePath)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return data, err
	}
	evidenceDir := filepath.Join(root, "sessions", recordID, "evidence")
	defaultPack := filepath.Join(evidenceDir, DefaultEvidencePack)
	if out, found, packErr := readEvidenceFromPack(defaultPack, evidenceID); packErr != nil {
		return nil, packErr
	} else if found {
		return out, nil
	}
	entries, dirErr := os.ReadDir(evidenceDir)
	if dirErr != nil {
		if errors.Is(dirErr, fs.ErrNotExist) {
			return nil, err
		}
		return nil, dirErr
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == DefaultEvidencePack || !validPackName(name) {
			continue
		}
		if entry.Type()&fs.ModeSymlink != 0 || entry.IsDir() {
			continue
		}
		if out, found, packErr := readEvidenceFromPack(filepath.Join(evidenceDir, name), evidenceID); packErr != nil {
			return nil, packErr
		} else if found {
			return out, nil
		}
	}
	return nil, err
}

func readEvidenceFromPack(packPath, evidenceID string) ([]byte, bool, error) {
	spans, fileSize, err := loadCachedPackIndex(packPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	span, ok := spans[evidenceID]
	if !ok || span.offset < 0 || span.length <= 0 || span.offset+span.length > fileSize {
		return nil, false, nil
	}
	file, openErr := os.Open(packPath)
	if openErr != nil {
		if errors.Is(openErr, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, openErr
	}
	out := make([]byte, span.length)
	_, readErr := io.ReadFull(io.NewSectionReader(file, span.offset, span.length), out)
	closeErr := file.Close()
	if readErr != nil {
		return nil, false, readErr
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	return out, true, nil
}

func loadCachedPackIndex(packPath string) (map[string]packSpan, int64, error) {
	cleanPath := filepath.Clean(packPath)
	info, statErr := os.Stat(cleanPath)
	if statErr != nil {
		return nil, 0, statErr
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fs.ErrNotExist
	}
	packReaderCache.mu.Lock()
	if packReaderCache.entries != nil {
		if cached, ok := packReaderCache.entries[cleanPath]; ok &&
			cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
			packReaderCache.mu.Unlock()
			return cached.spans, cached.size, nil
		}
	}
	packReaderCache.mu.Unlock()

	file, err := os.Open(cleanPath)
	if err != nil {
		return nil, 0, err
	}
	openInfo, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return nil, 0, statErr
	}
	if !openInfo.Mode().IsRegular() {
		_ = file.Close()
		return nil, 0, fs.ErrNotExist
	}
	spans, _, scanErr := scanPackIndex(file, openInfo.Size())
	closeErr := file.Close()
	if scanErr != nil {
		return nil, 0, scanErr
	}
	if closeErr != nil {
		return nil, 0, closeErr
	}

	packReaderCache.mu.Lock()
	if packReaderCache.entries == nil {
		packReaderCache.entries = make(map[string]cachedPackIndex)
	}
	if len(packReaderCache.entries) >= maxCachedPackIndexes {
		clear(packReaderCache.entries)
	}
	packReaderCache.entries[cleanPath] = cachedPackIndex{
		size:    openInfo.Size(),
		modTime: openInfo.ModTime(),
		spans:   spans,
	}
	packReaderCache.mu.Unlock()
	return spans, openInfo.Size(), nil
}

// countPackEntries returns the number of complete screenshots stored in a pack
// file, falling back to 1 when the file cannot be indexed or holds no complete
// entries so non-empty/corrupt packs remain visible to cleanup UI.
func (s *Store) countPackEntries(packPath string, fileSize int64) int {
	if _, isOS := s.fs.(osFS); isOS {
		if spans, _, err := loadCachedPackIndex(packPath); err == nil && len(spans) > 0 {
			return len(spans)
		}
		return 1
	}
	file, err := s.fs.OpenFile(packPath, os.O_RDONLY, 0)
	if err != nil {
		return 1
	}
	spans, _, scanErr := scanPackIndex(file, fileSize)
	_ = file.Close()
	if scanErr != nil || len(spans) == 0 {
		return 1
	}
	return len(spans)
}

// verifyPackedEvidenceContext verifies every packed evidence entry grouped by
// pack file. Real OS files use concurrent ReaderAt workers with reusable
// buffers; custom FS implementations fall back to sequential streaming.
func (s *Store) verifyPackedEvidenceContext(ctx context.Context, recordID, packName string, entries []EvidenceFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	packPath := s.evidencePackPath(recordID, packName)
	unreadable, statErr := s.evidencePathUnreadableLocked(packPath)
	if err := ctx.Err(); err != nil {
		return err
	}
	if statErr != nil {
		return fmt.Errorf("evidence pack %q: %w", packName, statErr)
	}
	if unreadable {
		return unusableGeneration(fmt.Errorf("evidence pack %q is not a readable regular file", packName))
	}
	info, statErr := s.fs.Stat(packPath)
	if err := ctx.Err(); err != nil {
		return err
	}
	if statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return unusableGeneration(fmt.Errorf("evidence pack %q: %w", packName, statErr))
		}
		return fmt.Errorf("evidence pack %q: %w", packName, statErr)
	}
	fileSize := info.Size()
	for _, ev := range entries {
		if ev.Offset < 0 || ev.Offset+ev.ByteLength > fileSize {
			return unusableGeneration(fmt.Errorf("evidence %q: pack %q is %d bytes on disk, want end offset %d",
				ev.ID, packName, fileSize, ev.Offset+ev.ByteLength))
		}
	}

	file, err := s.fs.OpenFile(packPath, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return unusableGeneration(fmt.Errorf("evidence pack %q: %w", packName, err))
		}
		return fmt.Errorf("evidence pack %q: %w", packName, err)
	}

	if ra, ok := file.(io.ReaderAt); ok {
		verifyErr := verifyPackedReaderAt(ctx, ra, entries)
		closeErr := file.Close()
		if verifyErr != nil {
			return verifyErr
		}
		if closeErr != nil {
			return fmt.Errorf("evidence pack %q: close: %w", packName, closeErr)
		}
		return nil
	}
	return verifyPackedSequential(ctx, s, packPath, packName, file, entries)
}

func verifyPackedReaderAt(ctx context.Context, ra io.ReaderAt, entries []EvidenceFile) error {
	workers := min(runtime.GOMAXPROCS(0), 8)
	if len(entries) < 4 || workers <= 1 {
		buf := make([]byte, 32*1024)
		hasher := sha256.New()
		for _, ev := range entries {
			if err := verifyOnePackedSpan(ctx, ra, ev, hasher, buf); err != nil {
				return err
			}
		}
		return nil
	}
	if workers > len(entries) {
		workers = len(entries)
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan EvidenceFile, workers*2)
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	recordErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 32*1024)
			hasher := sha256.New()
			for ev := range jobs {
				if err := verifyOnePackedSpan(workCtx, ra, ev, hasher, buf); err != nil {
					recordErr(err)
					return
				}
			}
		}()
	}
	for _, ev := range entries {
		select {
		case <-workCtx.Done():
			break
		case jobs <- ev:
		}
		if workCtx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}

func verifyOnePackedSpan(ctx context.Context, ra io.ReaderAt, ev EvidenceFile, hasher hashWriter, buf []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	hasher.Reset()
	sr := io.NewSectionReader(ra, ev.Offset, ev.ByteLength)
	size, err := copyContextBuf(ctx, hasher, sr, buf)
	if err != nil {
		return fmt.Errorf("evidence %q: read: %w", ev.ID, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if size != ev.ByteLength {
		return unusableGeneration(fmt.Errorf("evidence %q: %d bytes on disk, want %d", ev.ID, size, ev.ByteLength))
	}
	var sum [sha256.Size]byte
	if hex.EncodeToString(hasher.Sum(sum[:0])) != ev.SHA256 {
		return unusableGeneration(fmt.Errorf("evidence %q: digest mismatch", ev.ID))
	}
	return nil
}

type hashWriter interface {
	io.Writer
	Reset()
	Sum(b []byte) []byte
}

func verifyPackedSequential(ctx context.Context, s *Store, packPath, packName string, file File, entries []EvidenceFile) error {
	cur := file
	defer func() {
		if cur != nil {
			_ = cur.Close()
		}
	}()
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b EvidenceFile) int {
		if a.Offset < b.Offset {
			return -1
		}
		if a.Offset > b.Offset {
			return 1
		}
		return 0
	})
	buf := make([]byte, 32*1024)
	hasher := sha256.New()
	var pos int64
	for _, ev := range sorted {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ev.Offset < pos {
			// Overlapping offsets are rare; close the current handle and reopen
			// cleanly from byte 0 so no file descriptor leaks.
			if closeErr := cur.Close(); closeErr != nil {
				cur = nil
				return fmt.Errorf("evidence pack %q: close: %w", packName, closeErr)
			}
			cur = nil
			reopened, err := s.fs.OpenFile(packPath, os.O_RDONLY, 0)
			if err != nil {
				return fmt.Errorf("evidence %q: %w", ev.ID, err)
			}
			cur = reopened
			pos = 0
		}
		if ev.Offset > pos {
			skipped, err := copyContextBuf(ctx, io.Discard, io.LimitReader(cur, ev.Offset-pos), buf)
			if err != nil {
				return fmt.Errorf("evidence %q: seek: %w", ev.ID, err)
			}
			pos += skipped
			if pos != ev.Offset {
				return unusableGeneration(fmt.Errorf("evidence %q: pack truncated before offset %d", ev.ID, ev.Offset))
			}
		}
		hasher.Reset()
		size, err := copyContextBuf(ctx, hasher, io.LimitReader(cur, ev.ByteLength), buf)
		if err != nil {
			return fmt.Errorf("evidence %q: read: %w", ev.ID, err)
		}
		pos += size
		if err := ctx.Err(); err != nil {
			return err
		}
		if size != ev.ByteLength {
			return unusableGeneration(fmt.Errorf("evidence %q: %d bytes on disk, want %d", ev.ID, size, ev.ByteLength))
		}
		var sum [sha256.Size]byte
		if hex.EncodeToString(hasher.Sum(sum[:0])) != ev.SHA256 {
			return unusableGeneration(fmt.Errorf("evidence %q: digest mismatch", ev.ID))
		}
	}
	closeErr := cur.Close()
	cur = nil
	if closeErr != nil {
		return fmt.Errorf("evidence pack %q: close: %w", packName, closeErr)
	}
	return nil
}

func (s *Store) syncPackFile(recordID, packName string) error {
	file, err := s.fs.OpenFile(s.evidencePackPath(recordID, packName), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
