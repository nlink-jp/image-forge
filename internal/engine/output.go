package engine

import (
	"fmt"
	"path/filepath"
	"strings"
)

// OutputPath returns the file path for image i of a batch of `total`. For a
// single image it returns base unchanged; for batches it inserts the index
// before the extension (out.png -> out-0.png, out-1.png, ...). Exported so a
// caller that hands the engine one name can find every image it wrote.
func OutputPath(base string, i, total int) string {
	if base == "" {
		base = "out.png"
	}
	if total <= 1 {
		return base
	}
	ext := filepath.Ext(base)
	if ext == "" {
		ext = ".png"
	}
	return fmt.Sprintf("%s-%d%s", strings.TrimSuffix(base, ext), i, ext)
}
