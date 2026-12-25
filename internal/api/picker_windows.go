//go:build windows

package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/ncruces/zenity"
)

// pickFolderWindows shows the native Common Item Dialog in folder
// mode (IFileDialog with FOS_PICKFOLDERS): Explorer chrome with
// address bar, breadcrumbs and recent places, hosted in-process by
// the zenity library — no helper subprocess, no console window, and
// the chosen path never transits a redirected stdout pipe.
func pickFolderWindows(ctx context.Context, startDir string) (*string, error) {
	ctx, cancel := context.WithTimeout(ctx, pickerTimeout)
	defer cancel()
	opts := []zenity.Option{
		zenity.Context(ctx),
		zenity.Title("Choose folder"),
		zenity.Directory(),
	}
	if startDir != "" {
		opts = append(opts, zenity.Filename(startDir))
	}
	chosen, err := zenity.SelectFile(opts...)
	if err != nil {
		if errors.Is(err, zenity.ErrCanceled) {
			return nil, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &pickerError{msg: "Folder picker timed out"}
		}
		return nil, &pickerError{msg: fmt.Sprintf("Folder picker failed: %v", err)}
	}
	return &chosen, nil
}
