package utils

import (
	"path"
	"strconv"

	"github.com/phishingclub/phishingclub/errs"
)

// CompareFileSizeFromString reports whether fileSize in bytes is within the maximum
// given in megabytes as a string
func CompareFileSizeFromString(fileSize int64, maxSizeInMB string) (bool, error) {
	maxFileSizeMB, err := strconv.Atoi(maxSizeInMB)
	if err != nil {
		return false, errs.Wrap(err)
	}
	maxSizeBytes := maxFileSizeMB * 1024 * 1024
	if fileSize > int64(maxSizeBytes) {
		return false, nil
	}
	return true, nil
}

// ReadableFileName shortens a long file name for messages, keeping the start
// and the extension
func ReadableFileName(filename string) string {
	maxLength := 24
	name := path.Base(filename)
	if len(name) <= maxLength {
		return name
	}

	// Keep equal parts from start and end
	// Example: "very-long-filename-123.pdf" -> "very-l...123.pdf"
	ext := path.Ext(name)                 // gets ".pdf"
	basename := name[:len(name)-len(ext)] // removes extension

	// Calculate how many chars to keep on each end
	// -3 for "..." and divide remaining space by 2
	keepLength := (maxLength - 3 - len(ext)) / 2

	return basename[:keepLength] + "..." + basename[len(basename)-keepLength:] + ext
}
