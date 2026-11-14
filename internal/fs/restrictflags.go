package fs

// noPutBack is ClearRestrictingFlags' putBack where it cleared nothing.
func noPutBack() error { return nil }

// ClearRestrictingFlagsHeld is ClearRestrictingFlags for a file whose name
// the restore is about to remove, or rename another file over (a hard link
// broken, a file replaced): when it clears any flags, it holds the file
// open (O_RDONLY|O_NOFOLLOW|O_NONBLOCK) until putBack, which sets them again
// on that file, through the descriptor, wherever its names are by then, and
// closes it.  So the file's other names, outside the target too, keep its
// flags; a file left without a name needs none.  putBack must be called,
// once.  What can't be held (a symbolic link on the BSDs, which can't be
// opened; a file the restore may not open) is cleared by
// ClearRestrictingFlags, whose putBack goes by path: once the name is gone,
// there is nothing to do, but for a file with other names, which may have
// lost its flags, and putBack says so.
func ClearRestrictingFlagsHeld(path string) (putBack func() error) {
	return clearRestrictingFlagsHeld(path)
}
