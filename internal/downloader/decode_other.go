//go:build !windows

package downloader

func decodeHostBytes(b []byte) string {
	return string(b)
}
