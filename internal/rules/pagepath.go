package rules

import "strings"

// NonPageExtensions are the file extensions of paths that are no pages.
var NonPageExtensions = []string{
	// images
	"jpg", "jpeg", "png", "apng", "gif", "bmp", "webp", "svg", "tif", "tiff", "avif", "ico",
	// documents
	"css", "js", "js.map", "json", "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "csv", "xml", "yaml",
	// media
	"mp3", "wav", "flac", "mp4", "avi", "mov", "mkv", "webm", "ogg", "wmv",
	// archive
	"zip", "tar", "gz", "7z", "rar", "bak", "sql", "tgz",
	// server
	"env", "ini", "sh", "inc", "exe", "settings", "back", "fileupload", "conf",
}

// PagePath normalizes a page path the way every side does, so entry pages and page views read
// the same path: it strips one trailing slash (except for "/") and keeps the case, because entry
// pages were never lowercased and stored data must not move. ok is false for paths of files that
// are no pages. Query strings, fragments and length limits are up to the caller.
func PagePath(path string) (normalized string, ok bool) {
	if path != "/" {
		path = strings.TrimSuffix(path, "/")
	}

	if HasNonPageExtension(path) {
		return "", false
	}

	return path, true
}

// HasNonPageExtension matches only a dotted extension of the last path segment, so slugs that
// merely end in those letters (/accept-json, /commit-hash, /holding-you-back) stay pages.
func HasNonPageExtension(path string) bool {
	segment := path
	if index := strings.LastIndex(path, "/"); index >= 0 {
		segment = path[index+1:]
	}
	segment = strings.ToLower(segment)

	for _, extension := range NonPageExtensions {
		if rest, found := strings.CutSuffix(segment, extension); found && strings.HasSuffix(rest, ".") {
			return true
		}
	}

	return false
}
