package syncplan

import "errors"

var ErrFilteredCaptureUnsupported = errors.New("filtered dataset capture is not available; explicit full capture only")

// RequireFullCapture is the capture boundary for a requested selection. A
// preview never authorizes capture, and an omitted/default mode is not all.
func RequireFullCapture(selection Selection) error {
	if selection.Mode != All || len(selection.Include) != 0 || len(selection.Exclude) != 0 {
		return ErrFilteredCaptureUnsupported
	}
	return nil
}
