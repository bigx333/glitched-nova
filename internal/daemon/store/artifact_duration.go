package store

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// Recording metadata is optional. Streamed or fragmented containers may
// omit their duration. Read only headers and never decode media or run tools.
func recordingDuration(data []byte, contentType string) float64 {
	if contentType == "video/webm" {
		segment := ebmlChild(data, 0x18538067)
		info := ebmlChild(segment, 0x1549a966)
		scale := uint64(1_000_000) // default nanoseconds per tick
		if raw := ebmlChild(info, 0x2ad7b1); len(raw) > 0 && len(raw) <= 8 {
			scale = 0
			for _, b := range raw {
				scale = scale<<8 | uint64(b)
			}
		}
		raw := ebmlChild(info, 0x4489)
		var ticks float64
		switch len(raw) {
		case 4:
			ticks = float64(math.Float32frombits(binary.BigEndian.Uint32(raw)))
		case 8:
			ticks = math.Float64frombits(binary.BigEndian.Uint64(raw))
		}
		if seconds := ticks * float64(scale) / 1e9; seconds > 0 && seconds < math.MaxInt64 {
			return seconds
		}
		return 0
	}
	// MP4 and QuickTime movie headers store creation and modification
	// timestamps before the timescale and duration. Version 1 widens them.
	header := movieBox(movieBox(data, "moov"), "mvhd")
	var scale uint32
	var ticks uint64
	switch {
	case len(header) >= 20 && header[0] == 0:
		scale = binary.BigEndian.Uint32(header[12:])
		ticks = uint64(binary.BigEndian.Uint32(header[16:]))
		if ticks == math.MaxUint32 {
			return 0
		}
	case len(header) >= 32 && header[0] == 1:
		scale = binary.BigEndian.Uint32(header[20:])
		ticks = binary.BigEndian.Uint64(header[24:])
	}
	if scale == 0 || ticks >= math.MaxInt64 {
		return 0
	}
	return float64(ticks) / float64(scale)
}

func movieBox(data []byte, kind string) []byte {
	for len(data) >= 8 {
		size := uint64(binary.BigEndian.Uint32(data))
		start := 8
		if size == 1 && len(data) >= 16 {
			size = binary.BigEndian.Uint64(data[8:])
			start = 16
		}
		if size < uint64(start) || size > uint64(len(data)) {
			return nil
		}
		if string(data[4:8]) == kind {
			return data[start:size]
		}
		data = data[size:]
	}
	return nil
}

// EBML IDs keep their leading size bit. Lengths strip it, with an all-ones
// value denoting an unknown-length element extending to the end of the input.
func ebmlChild(data []byte, want uint32) []byte {
	for len(data) > 1 {
		n := bits.LeadingZeros8(data[0]) + 1
		if n > 4 || n >= len(data) {
			return nil
		}
		var id uint32
		for _, b := range data[:n] {
			id = id<<8 | uint32(b)
		}
		data = data[n:]
		n = bits.LeadingZeros8(data[0]) + 1
		if n > 8 || n > len(data) {
			return nil
		}
		size := uint64(data[0] & (0xff >> n))
		for _, b := range data[1:n] {
			size = size<<8 | uint64(b)
		}
		data = data[n:]
		if size == 1<<(7*n)-1 {
			size = uint64(len(data))
		}
		if size > uint64(len(data)) {
			return nil
		}
		if id == want {
			return data[:size]
		}
		data = data[size:]
	}
	return nil
}
