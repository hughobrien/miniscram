package main

import (
	"errors"
	"fmt"
	"io"
)

const errorSectorsListCap = 10000

// SessionGap describes the inter-session gap between session N and
// session N+1 on a multi-session disc. The three sub-regions appear
// in disc order: session-N lead-out, session-(N+1) lead-in, session-
// (N+1) pregap. Sectors sum to the total detected gap.
type SessionGap struct {
	StartLBA       int32 // first LBA of LeadoutSectors
	LeadoutSectors int32 // session-N lead-out (Mode 0 scrambled zero)
	LeadinSectors  int32 // session-(N+1) lead-in (zeros)
	PregapSectors  int32 // session-(N+1) pregap (Mode 1 scrambled zero)
}

// region classifies an LBA into one of the seven structural regions
// BuildEpsilonHat emits content for.
type region int

const (
	regionLeadin region = iota
	regionPregap
	regionBin
	regionGapLeadout
	regionGapLeadin
	regionGapPregap
	regionLeadout
)

// BuildParams holds everything BuildEpsilonHat needs to know about the
// disc layout. Note LeadinLBA is parameterised so unit tests can use a
// truncated layout (no real leadin) while real Redumper input uses
// LBALeadinStart = -45150.
type BuildParams struct {
	LeadinLBA        int32
	WriteOffsetBytes int
	ScramSize        int64
	BinFirstLBA      int32
	BinSectorCount   int32
	Tracks           []Track
	SessionGaps      []SessionGap // empty for single-session discs
}

// LayoutMismatchError indicates the lockstep pre-check found enough
// mismatches to prove that the caller's parameters don't actually
// describe the .scram on disk.
type LayoutMismatchError struct {
	BinSectors        int32
	MismatchedSectors int
	ErrorSectors      []int32 // capped at 10 for the message
	MismatchRatio     float64
}

func (e *LayoutMismatchError) Error() string {
	count := e.MismatchedSectors
	if count == 0 {
		count = len(e.ErrorSectors)
	}
	return fmt.Sprintf("layout mismatch: %d/%d sectors differ (%.1f%%); first mismatched LBAs: %v",
		count, e.BinSectors, e.MismatchRatio*100, e.ErrorSectors)
}

const layoutMismatchAbortRatio = 0.05

// generateMode1ZeroSector returns the scrambled bytes of a Mode 1
// sector with all-zero user data and a BCD MSF header for the given
// LBA. This is the standard pregap and leadout content for CD-ROMs
// mastered with Mode 1 zero sectors in those regions.
func generateMode1ZeroSector(lba int32) [SectorSize]byte {
	var sec [SectorSize]byte
	copy(sec[:SyncLen], Sync[:])
	msf := LBAToBCDMSF(lba)
	sec[12] = msf[0]
	sec[13] = msf[1]
	sec[14] = msf[2]
	sec[15] = 0x01
	edc := ComputeEDC(sec[:2064])
	sec[2064] = edc[0]
	sec[2065] = edc[1]
	sec[2066] = edc[2]
	sec[2067] = edc[3]
	// bytes 2068..2075 already zero (intermediate)
	ComputeECC(&sec)
	Scramble(&sec)
	return sec
}

// generateLeadoutSector returns the scrambled bytes of a Mode 0 zero
// sector for the given LBA: sync + BCD MSF header + mode 0x00 + 2336
// zeros, all scrambled. This matches the convention used by Redumper-
// dumped Deus Ex (and likely most commercial CD-ROMs) for the leadout
// region — the disc's "this is the end" filler.
//
// Use for LBAs at or after the bin's last sector. For pregap (LBAs in
// [-150, BinFirstLBA)) use generateMode1ZeroSector instead.
func generateLeadoutSector(lba int32) [SectorSize]byte {
	var sec [SectorSize]byte
	copy(sec[:SyncLen], Sync[:])
	msf := LBAToBCDMSF(lba)
	sec[12] = msf[0]
	sec[13] = msf[1]
	sec[14] = msf[2]
	sec[15] = 0x00 // Mode 0 (per ECMA-130 §14.2)
	// Bytes 16..2351 stay zero. No EDC, no ECC.
	Scramble(&sec)
	return sec
}

// trackModeAt returns the mode of the track whose first LBA is <= lba.
// Returns "" for LBAs that precede the first track (leadin/pregap).
// Callers should only consult this for LBAs known to fall inside the
// .bin coverage range — leadin/pregap/leadout sectors are emitted as
// zeros or scrambled-zeros directly, never via trackModeAt.
func trackModeAt(tracks []Track, lba int32) string {
	mode := ""
	for _, tr := range tracks {
		if tr.FirstLBA <= lba {
			mode = tr.Mode
		} else {
			break
		}
	}
	return mode
}

// regionAt classifies an LBA into one of the seven structural
// regions BuildEpsilonHat emits content for. Inter-session gaps
// take precedence over bin regions: a gap LBA may sit inside the
// closed interval [tracks[0].FirstLBA, lastTrack.FirstLBA+lastSize),
// and the gap classification wins.
func regionAt(lba int32, tracks []Track, gaps []SessionGap) region {
	if lba < LBAPregapStart {
		return regionLeadin
	}
	for _, g := range gaps {
		end := g.StartLBA + g.LeadoutSectors + g.LeadinSectors + g.PregapSectors
		if lba < g.StartLBA || lba >= end {
			continue
		}
		switch {
		case lba < g.StartLBA+g.LeadoutSectors:
			return regionGapLeadout
		case lba < g.StartLBA+g.LeadoutSectors+g.LeadinSectors:
			return regionGapLeadin
		default:
			return regionGapPregap
		}
	}
	if len(tracks) > 0 && lba < tracks[0].FirstLBA {
		return regionPregap
	}
	for _, t := range tracks {
		sectors := int32(t.Size / int64(SectorSize))
		if lba >= t.FirstLBA && lba < t.FirstLBA+sectors {
			return regionBin
		}
	}
	return regionLeadout
}

// BuildEpsilonHat writes the reconstructed scrambled image to out.
//
// If scram is non-nil, every byte written is compared against scram in
// lockstep. onMismatch (if non-nil) is invoked for each contiguous
// run of mismatching bytes, with the file offset of the run start and
// the *scram* bytes (so the caller can encode delta records).
//
// Returns the list of LBAs that contained at least one mismatch
// (capped at errorSectorsListCap) and the count of mismatched sectors
// (uncapped). The caller decides what to do with this — see
// CheckLayoutMismatch.
//
// scram == nil implies onMismatch is ignored. The function does not
// emit anything on its own beyond writing to out; callers that need
// a delta payload supply onMismatch via a DeltaEncoder.
func BuildEpsilonHat(
	out io.Writer,
	p BuildParams,
	bin io.Reader,
	scram io.Reader,
	onMismatch func(off int64, scramRun []byte),
) ([]int32, int, int, error) {
	if p.ScramSize <= 0 {
		return nil, 0, 0, errors.New("ScramSize must be positive")
	}
	totalLBAs := TotalLBAs(p.ScramSize, p.WriteOffsetBytes)
	endLBA := p.LeadinLBA + totalLBAs

	var errLBAs []int32
	var mismatchedSectors int
	var passThroughs int
	var scramCur int64
	var run []byte
	var runStart int64

	var written int64
	if p.WriteOffsetBytes > 0 {
		leadZeroLen := int64(p.WriteOffsetBytes)
		if leadZeroLen > p.ScramSize {
			leadZeroLen = p.ScramSize
		}
		zeros := make([]byte, leadZeroLen)
		if _, err := out.Write(zeros); err != nil {
			return nil, 0, 0, err
		}
		written = leadZeroLen
		if scram != nil {
			leadScram := make([]byte, leadZeroLen)
			if _, err := io.ReadFull(scram, leadScram); err != nil {
				return nil, 0, 0, fmt.Errorf("reading scram at 0: %w", err)
			}
			scramCur = leadZeroLen
			leadMismatch := false
			for i := int64(0); i < leadZeroLen; i++ {
				if leadScram[i] != 0 {
					if len(run) == 0 {
						runStart = i
					}
					run = append(run, leadScram[i])
					leadMismatch = true
				} else if len(run) > 0 {
					if onMismatch != nil {
						onMismatch(runStart, run)
					}
					run = run[:0]
				}
			}
			if leadMismatch {
				mismatchedSectors++
				if len(errLBAs) < errorSectorsListCap {
					errLBAs = append(errLBAs, p.LeadinLBA-1)
				}
			}
		}
		if written >= p.ScramSize {
			if scram != nil && len(run) > 0 && onMismatch != nil {
				onMismatch(runStart, run)
			}
			return errLBAs, mismatchedSectors, passThroughs, nil
		}
	}
	skipFirst := 0
	if p.WriteOffsetBytes < 0 {
		skipFirst = -p.WriteOffsetBytes
	}

	binBuf := make([]byte, SectorSize)
	scramBuf := make([]byte, SectorSize)

	advanceScram := func(target int64) error {
		if scram == nil || target <= scramCur {
			return nil
		}
		if _, err := io.CopyN(io.Discard, scram, target-scramCur); err != nil {
			return fmt.Errorf("advancing scram to %d: %w", target, err)
		}
		scramCur = target
		return nil
	}

	for lba := p.LeadinLBA; lba < endLBA; lba++ {
		var sec [SectorSize]byte
		switch regionAt(lba, p.Tracks, p.SessionGaps) {
		case regionLeadin:
			// zeros
		case regionPregap:
			// Audio-leading discs have silent audio (PCM zeros) in
			// the track-1 pregap, not scrambled Mode 1 zero. Single-
			// session data discs keep the historical Mode 1 emission.
			if len(p.Tracks) > 0 && p.Tracks[0].Mode == "AUDIO" {
				// zeros
			} else {
				sec = generateMode1ZeroSector(lba)
			}
		case regionBin:
			if _, err := io.ReadFull(bin, binBuf); err != nil {
				return nil, 0, 0, fmt.Errorf("reading bin LBA %d: %w", lba, err)
			}
			copy(sec[:], binBuf)
			if trackModeAt(p.Tracks, lba) != "AUDIO" {
				// Mirror redumper's Scrambler::descramble() decision
				// (cd/cd_scrambler.ixx:23-61). Scramble bin only when it
				// holds the descrambled form ("pass" sectors). For "fail"
				// sectors, .bin == .scram for the LBA — passing through
				// preserves the original disc bytes without an override.
				if classifyBinSector(sec[:], lba) {
					Scramble(&sec)
				} else {
					passThroughs++
				}
			}
		case regionGapLeadout:
			sec = generateLeadoutSector(lba)
		case regionGapLeadin:
			// zeros
		case regionGapPregap:
			sec = generateMode1ZeroSector(lba)
		case regionLeadout:
			sec = generateLeadoutSector(lba)
		}

		secBytes := sec[:]
		// skipFirst can exceed one sector (offsets up to ±4704 = 2 sectors).
		// Drain whole sectors here: bin's io.ReadFull above advances in
		// lockstep with lba, scram is read lazily via advanceScram, and no
		// run is open yet because we're still in the leadin-drain phase.
		if skipFirst >= len(sec) {
			skipFirst -= len(sec)
			continue
		}
		if skipFirst > 0 {
			secBytes = secBytes[skipFirst:]
			skipFirst = 0
		}
		remain := p.ScramSize - written
		if int64(len(secBytes)) > remain {
			secBytes = secBytes[:remain]
		}
		hatStart := written
		if _, err := out.Write(secBytes); err != nil {
			return nil, 0, 0, err
		}
		written += int64(len(secBytes))

		if scram != nil {
			if err := advanceScram(hatStart); err != nil {
				return nil, 0, 0, err
			}
			if _, err := io.ReadFull(scram, scramBuf[:len(secBytes)]); err != nil {
				return nil, 0, 0, fmt.Errorf("reading scram at %d: %w", hatStart, err)
			}
			scramCur = hatStart + int64(len(secBytes))

			sectorMismatch := false
			for i := 0; i < len(secBytes); i++ {
				if secBytes[i] != scramBuf[i] {
					if len(run) == 0 {
						runStart = hatStart + int64(i)
					}
					run = append(run, scramBuf[i])
					sectorMismatch = true
				} else if len(run) > 0 {
					if onMismatch != nil {
						onMismatch(runStart, run)
					}
					run = run[:0]
				}
			}
			if sectorMismatch {
				mismatchedSectors++
				if len(errLBAs) < errorSectorsListCap {
					errLBAs = append(errLBAs, lba)
				}
			}
		}
		if written >= p.ScramSize {
			break
		}
	}
	if scram != nil && len(run) > 0 && onMismatch != nil {
		onMismatch(runStart, run)
	}

	return errLBAs, mismatchedSectors, passThroughs, nil
}

// CheckLayoutMismatch returns *LayoutMismatchError when the mismatch
// ratio exceeds layoutMismatchAbortRatio. Callers that have a scram to
// compare against (Pack) run this; callers that don't (Unpack) skip it.
func CheckLayoutMismatch(errLBAs []int32, mismatchedSectors int, totalDiscSectors int32) error {
	if totalDiscSectors <= 0 {
		return nil
	}
	ratio := float64(mismatchedSectors) / float64(totalDiscSectors)
	if ratio <= layoutMismatchAbortRatio {
		return nil
	}
	head := errLBAs
	if len(head) > 10 {
		head = head[:10]
	}
	return &LayoutMismatchError{
		BinSectors:        totalDiscSectors,
		MismatchedSectors: mismatchedSectors,
		ErrorSectors:      head,
		MismatchRatio:     ratio,
	}
}

// Canonical sub-region sizes for a CD-Extra inter-session gap.
// Redumper's printCUE uses these as the standard minima:
// CD_LEADOUT_MIN_SIZE = 6750, CD_LEADIN_MIN_SIZE = 4500,
// CD_PREGAP_SIZE = 150.
const (
	sessionGapPregapSectors = 150
	sessionGapLeadinSectors = 4500
)

// derivedSessionGaps reconstructs SessionGap entries from a tracks
// slice whose FirstLBAs have already been adjusted for inter-session
// gaps (i.e. as written into the manifest by Pack). The total gap
// between sessions is the LBA jump between the last track of session
// N and the first track of session N+1; we split it using the
// canonical pregap/leadin minima and put any slack into the leadout.
//
// Returns one SessionGap per session boundary, in order. Empty for
// single-session discs.
func derivedSessionGaps(tracks []Track) []SessionGap {
	if len(tracks) < 2 {
		return nil
	}
	var gaps []SessionGap
	for i := 1; i < len(tracks); i++ {
		prev, cur := tracks[i-1], tracks[i]
		if cur.Session <= prev.Session {
			continue
		}
		prevEnd := prev.FirstLBA + int32(prev.Size/int64(SectorSize))
		total := cur.FirstLBA - prevEnd
		if total <= 0 {
			continue
		}
		leadout := total - sessionGapLeadinSectors - sessionGapPregapSectors
		if leadout < 0 {
			leadout = 0
		}
		gaps = append(gaps, SessionGap{
			StartLBA:       prevEnd,
			LeadoutSectors: leadout,
			LeadinSectors:  sessionGapLeadinSectors,
			PregapSectors:  sessionGapPregapSectors,
		})
	}
	return gaps
}
