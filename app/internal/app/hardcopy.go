// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/labeth/open-dso-core/fsguard"
)

// uDisk is the USB stick's mount point (PRINT saves screenshots there).
const uDisk = "/usr/bin/siglent/usr/media/U-disk0"

// syncDir puts a directory's names on the medium.
var syncDir = fsguard.SyncDir

// mountedAt reports a filesystem mounted at dir.
// TRLC-LINKS: REQ-SDS-136
func mountedAt(dir string) bool {
	mounts, err := os.ReadFile("/proc/mounts")
	return err == nil && strings.Contains(string(mounts), " "+dir+" ")
}

// saveHardcopy writes png as the next free SDSnnnn.png in dir and returns
// its name once the stick has it: the picture is there if the power goes or
// the stick is pulled after. One that does not get whole on it (a full stick)
// is taken away.
// TRLC-LINKS: REQ-SDS-136
func saveHardcopy(dir string, png []byte) (string, error) {
	for n := 1; n < 10000; n++ {
		name := fmt.Sprintf("SDS%04d.png", n)
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // G302: a screenshot the owner copies off the stick
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := writeWhole(f, png); err != nil {
			_ = os.Remove(f.Name()) // a cut picture, as far as it can be
			return "", err
		}
		if err := syncDir(dir); err != nil {
			return "", err
		}
		return name, nil
	}
	return "", fmt.Errorf("%s: no free SDSnnnn.png name", dir)
}

// writeWhole writes b to f, puts it on the medium and closes f.
// TRLC-LINKS: REQ-SDS-136
func writeWhole(f interface {
	io.WriteCloser
	Sync() error
}, b []byte,
) error {
	_, err := f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
