package par2

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrInvalid means the bytes hold no usable par2 index.
var ErrInvalid = errors.New("invalid par2")

const (
	headerLen = 64
	// maxPacket bounds the packets read into memory; only recovery slices grow with the slice size.
	maxPacket = 1 << 22
	hash16k   = 16 << 10
)

var (
	typeMain     = packetType("PAR 2.0\x00Main")
	typeFileDesc = packetType("PAR 2.0\x00FileDesc")
	typeIFSC     = packetType("PAR 2.0\x00IFSC")
	typeRecovery = packetType("PAR 2.0\x00RecvSlic")
)

func packetType(s string) (t [16]byte) {
	copy(t[:], s)
	return t
}

// Index is what one par2 file says about its recovery set.
type Index struct {
	SetID     [16]byte
	SliceSize int64
	// Files are the recovery set's files, in the main packet's order.
	Files []Entry
	// RecoveryBlocks counts the recovery slice packets in this par2 file.
	RecoveryBlocks int
}

type Entry struct {
	ID      [16]byte
	Name    string
	Size    int64
	Hash    [16]byte
	Hash16k [16]byte
	Blocks  int
}

// DataBlocks is the number of source blocks in the set.
func (ix Index) DataBlocks() int {
	n := 0
	for _, e := range ix.Files {
		n += e.Blocks
	}
	return n
}

type packet struct {
	setID [16]byte
	typ   [16]byte
	body  []byte
}

// ParseIndex reads the packets of one par2 file of size bytes. Packets that fail their
// MD5 are skipped and the scan resumes at the next magic, as the par2 spec asks, so a
// file with a damaged article still yields what survived. Recovery slices are counted
// from their headers without reading their data.
func ParseIndex(r io.ReaderAt, size int64) (Index, error) {
	var (
		pkts     []packet
		recovery = map[[16]byte]map[int64]int{}
		hdr      [headerLen]byte
	)
	for pos := int64(0); pos+headerLen <= size; {
		if _, err := r.ReadAt(hdr[:], pos); err != nil {
			return Index{}, err
		}
		n, ok, err := readPacket(r, hdr[:], pos, size, &pkts, recovery)
		if err != nil {
			return Index{}, err
		}
		if ok {
			pos += n
			continue
		}
		next, err := findMagic(r, pos+1, size)
		if err != nil {
			return Index{}, err
		}
		if next < 0 {
			break
		}
		pos = next
	}
	return buildIndex(pkts, recovery)
}

func readPacket(r io.ReaderAt, hdr []byte, pos, size int64, pkts *[]packet, recovery map[[16]byte]map[int64]int) (int64, bool, error) {
	if !IsPar2(hdr) {
		return 0, false, nil
	}
	n := int64(binary.LittleEndian.Uint64(hdr[8:16]))
	if n < headerLen || n%4 != 0 || n > size-pos {
		return 0, false, nil
	}
	var setID, typ [16]byte
	copy(setID[:], hdr[32:48])
	copy(typ[:], hdr[48:64])
	if typ == typeRecovery {
		if recovery[setID] == nil {
			recovery[setID] = map[int64]int{}
		}
		recovery[setID][n]++
		return n, true, nil
	}
	if n > maxPacket {
		return 0, false, nil
	}
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, pos); err != nil {
		return 0, false, err
	}
	if md5.Sum(buf[32:]) != [16]byte(buf[16:32]) {
		return 0, false, nil
	}
	*pkts = append(*pkts, packet{setID: setID, typ: typ, body: buf[headerLen:]})
	return n, true, nil
}

func findMagic(r io.ReaderAt, from, size int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for from < size {
		n, err := r.ReadAt(buf[:min(int64(len(buf)), size-from)], from)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.Index(buf[:n], magic); i >= 0 {
			return from + int64(i), nil
		}
		if n < len(magic) {
			break
		}
		from += int64(n - len(magic) + 1)
	}
	return -1, nil
}

func buildIndex(pkts []packet, recovery map[[16]byte]map[int64]int) (Index, error) {
	var ix Index
	var ids [][16]byte
	found := false
	for _, p := range pkts {
		if p.typ != typeMain || len(p.body) < 12 {
			continue
		}
		ix.SetID = p.setID
		ix.SliceSize = int64(binary.LittleEndian.Uint64(p.body[0:8]))
		count := int(binary.LittleEndian.Uint32(p.body[8:12]))
		if ix.SliceSize <= 0 || ix.SliceSize%4 != 0 || len(p.body) < 12+16*count {
			return Index{}, fmt.Errorf("%w: bad main packet", ErrInvalid)
		}
		for i := range count {
			ids = append(ids, [16]byte(p.body[12+16*i:]))
		}
		found = true
		break
	}
	if !found {
		return Index{}, fmt.Errorf("%w: no main packet", ErrInvalid)
	}

	descs := map[[16]byte]Entry{}
	slices := map[[16]byte]int{}
	for _, p := range pkts {
		if p.setID != ix.SetID {
			continue
		}
		switch p.typ {
		case typeFileDesc:
			if len(p.body) < 56 {
				continue
			}
			e := Entry{
				ID:      [16]byte(p.body[0:16]),
				Hash:    [16]byte(p.body[16:32]),
				Hash16k: [16]byte(p.body[32:48]),
				Size:    int64(binary.LittleEndian.Uint64(p.body[48:56])),
				Name:    string(bytes.TrimRight(p.body[56:], "\x00")),
			}
			e.Blocks = int((e.Size + ix.SliceSize - 1) / ix.SliceSize)
			descs[e.ID] = e
		case typeIFSC:
			if len(p.body) >= 16 {
				slices[[16]byte(p.body[0:16])] = (len(p.body) - 16) / 20
			}
		}
	}
	for _, id := range ids {
		e, ok := descs[id]
		if !ok {
			return Index{}, fmt.Errorf("%w: no description for file %x", ErrInvalid, id)
		}
		if n, ok := slices[id]; ok && n != e.Blocks {
			return Index{}, fmt.Errorf("%w: %s has %d slice checksums for %d blocks", ErrInvalid, e.Name, n, e.Blocks)
		}
		ix.Files = append(ix.Files, e)
	}
	ix.RecoveryBlocks = recovery[ix.SetID][headerLen+4+ix.SliceSize]
	return ix, nil
}
