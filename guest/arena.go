package guest

// Static linear-memory arena layout:
//
//	[0 : BatchArenaCap]                — host <-> guest frames (240 KiB)
//	[BatchArenaCap : DefaultArenaCap]  — reserved for HostCall (16 KiB)
//
// Keeping HostCall in its own region guarantees a host callback inside a batch
// loop never clobbers the active input or output frame.
const (
	DefaultArenaCap     = 256 * 1024
	HostCallRegionBytes = 16 * 1024
	BatchArenaCap       = DefaultArenaCap - HostCallRegionBytes
)

var (
	arena     [DefaultArenaCap]byte
	arenaBase int32
)

// arenaOffset maps a host-supplied linear-memory pointer to a bounds-checked
// index inside arena. Returns (0, false) on any out-of-range pointer or length.
func arenaOffset(ptr, length int32) (int, bool) {
	if length < 0 {
		return 0, false
	}
	off := int(ptr - arenaBase)
	if off < 0 || off > len(arena) {
		return 0, false
	}
	if int(length) > len(arena)-off {
		return 0, false
	}
	return off, true
}

func arenaSlice(ptr, length int32) ([]byte, bool) {
	off, ok := arenaOffset(ptr, length)
	if !ok {
		return nil, false
	}
	return arena[off : off+int(length)], true
}

// SetArenaBase updates the base address of arena[0] (used by host init and tests).
func SetArenaBase(base int32) {
	arenaBase = base
}

// ArenaBase returns the linear-memory base address of arena[0].
func ArenaBase() int32 {
	return arenaBase
}

func alignUp(v, align int) int {
	return (v + align - 1) &^ (align - 1)
}
