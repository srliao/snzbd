package nntptest

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
)

var (
	errNoTerminator = errors.New("nntptest: missing NNTP terminator")
	errNoYEnd       = errors.New("nntptest: missing =yend")
	errNoYBegin     = errors.New("nntptest: missing =ybegin")
	errCRC          = errors.New("nntptest: crc mismatch")
	errSize         = errors.New("nntptest: size mismatch")
)

// decodeBody is a simple reference decoder. Input is a dot-stuffed body
// including the ".\r\n" terminator (without the status line). Header fields
// are returned as "ybegin.size", "ypart.begin", "yend.pcrc32", etc.
// On errNoYEnd / errCRC / errSize the data decoded so far is still returned.
func decodeBody(stuffed []byte) (data []byte, hdr map[string]string, err error) {
	hdr = map[string]string{}
	lines := bytes.Split(stuffed, []byte("\r\n"))
	// Last element is empty remainder after final CRLF (or partial junk).
	if len(lines) < 2 || len(lines[len(lines)-1]) != 0 || string(lines[len(lines)-2]) != "." {
		return nil, hdr, errNoTerminator
	}
	lines = lines[:len(lines)-2]
	sawBegin, sawEnd := false, false
	for _, ln := range lines {
		if len(ln) > 0 && ln[0] == '.' {
			ln = ln[1:]
		}
		switch {
		case bytes.HasPrefix(ln, []byte("=ybegin ")):
			parseKV("ybegin", string(ln[8:]), hdr)
			sawBegin = true
			continue
		case bytes.HasPrefix(ln, []byte("=ypart ")):
			parseKV("ypart", string(ln[7:]), hdr)
			continue
		case bytes.HasPrefix(ln, []byte("=yend ")):
			parseKV("yend", string(ln[6:]), hdr)
			sawEnd = true
			continue
		}
		if !sawBegin {
			return nil, hdr, errNoYBegin
		}
		for i := 0; i < len(ln); i++ {
			c := ln[i]
			if c == '=' && i+1 < len(ln) {
				i++
				c = ln[i] - 64
			}
			data = append(data, c-42)
		}
	}
	if !sawBegin {
		return nil, hdr, errNoYBegin
	}
	if !sawEnd {
		return data, hdr, errNoYEnd
	}
	if s, ok := hdr["yend.size"]; ok {
		if n, e := strconv.Atoi(s); e != nil || n != len(data) {
			return data, hdr, fmt.Errorf("%w: yend size %s, got %d", errSize, s, len(data))
		}
	}
	got := crc32.ChecksumIEEE(data)
	for _, k := range []string{"yend.pcrc32", "yend.crc32"} {
		v, ok := hdr[k]
		if !ok {
			continue
		}
		if k == "yend.crc32" && hdr["ybegin.part"] != "" {
			continue // whole-file CRC can't be checked from one part
		}
		want, e := strconv.ParseUint(v, 16, 32)
		if e != nil || uint32(want) != got {
			return data, hdr, fmt.Errorf("%w: %s=%s, computed %08x", errCRC, k, v, got)
		}
	}
	return data, hdr, nil
}

func parseKV(prefix, s string, hdr map[string]string) {
	// name= runs to end of line.
	if i := strings.Index(s, "name="); i >= 0 {
		hdr[prefix+".name"] = s[i+5:]
		s = s[:i]
	}
	for _, f := range strings.Fields(s) {
		if k, v, ok := strings.Cut(f, "="); ok {
			hdr[prefix+"."+k] = v
		}
	}
}
