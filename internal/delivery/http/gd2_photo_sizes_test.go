package http

import "testing"

// TC-1 (REQ-1): the largest fitting photo size wins; a missing file_size stays
// eligible; when nothing fits the reference is empty (unreadable).
func TestGD2LargestTelegramPhotoChoice(t *testing.T) {
	const limit = int64(5 * 1024 * 1024)
	for _, tc := range []struct {
		name  string
		sizes []tgPhotoSize
		want  string
	}{
		{"largest area fits", []tgPhotoSize{{FileID: "s", FileSize: 10, Width: 10, Height: 10}, {FileID: "l", FileSize: 20, Width: 40, Height: 40}}, "l"},
		{"oversized skipped", []tgPhotoSize{{FileID: "s", FileSize: 10, Width: 10, Height: 10}, {FileID: "huge", FileSize: limit + 1, Width: 99, Height: 99}}, "s"},
		{"exactly at the limit is allowed", []tgPhotoSize{{FileID: "edge", FileSize: limit, Width: 9, Height: 9}}, "edge"},
		{"missing file_size remains eligible", []tgPhotoSize{{FileID: "s", FileSize: 10, Width: 10, Height: 10}, {FileID: "nosize", Width: 50, Height: 50}}, "nosize"},
		{"same area prefers the larger file", []tgPhotoSize{{FileID: "a", FileSize: 5, Width: 10, Height: 10}, {FileID: "b", FileSize: 9, Width: 10, Height: 10}}, "b"},
		{"none fits", []tgPhotoSize{{FileID: "x", FileSize: limit + 1, Width: 1, Height: 1}}, ""},
		{"empty list", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := largestTelegramPhoto(tc.sizes); got.FileID != tc.want {
				t.Fatalf("got %q want %q", got.FileID, tc.want)
			}
		})
	}
}
