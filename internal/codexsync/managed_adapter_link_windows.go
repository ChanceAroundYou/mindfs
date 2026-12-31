//go:build windows

package codexsync

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// A directory junction does not require developer mode or privilege changes.
func createCompatibilityLink(target, link string) error {
	if err := os.Symlink(target, link); err == nil {
		return nil
	}
	target, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	native := `\??\` + target
	if strings.HasPrefix(target, `\\`) {
		native = `\??\UNC\` + strings.TrimPrefix(target, `\\`)
	}
	substitute, err := windows.UTF16FromString(native)
	if err != nil {
		return err
	}
	printName, err := windows.UTF16FromString(target)
	if err != nil {
		return err
	}
	subBytes := 2 * (len(substitute) - 1)
	printBytes := 2 * (len(printName) - 1)
	if subBytes+printBytes+12 > 65535 {
		return fmt.Errorf("junction target too long")
	}
	buf := make([]byte, 16+subBytes+2+printBytes+2)
	binary.LittleEndian.PutUint32(buf[0:4], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(len(buf)-8))
	binary.LittleEndian.PutUint16(buf[8:10], 0)
	binary.LittleEndian.PutUint16(buf[10:12], uint16(subBytes))
	binary.LittleEndian.PutUint16(buf[12:14], uint16(subBytes+2))
	binary.LittleEndian.PutUint16(buf[14:16], uint16(printBytes))
	for i, v := range substitute {
		binary.LittleEndian.PutUint16(buf[16+2*i:], v)
	}
	start := 16 + subBytes + 2
	for i, v := range printName {
		binary.LittleEndian.PutUint16(buf[start+2*i:], v)
	}
	if err = os.Mkdir(link, 0755); err != nil {
		return err
	}
	ptr, err := windows.UTF16PtrFromString(link)
	if err != nil {
		os.Remove(link)
		return err
	}
	h, err := windows.CreateFile(ptr, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		os.Remove(link)
		return err
	}
	var returned uint32
	err = windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &returned, nil)
	windows.CloseHandle(h)
	if err != nil {
		if cleanup := os.Remove(link); cleanup != nil {
			return fmt.Errorf("create junction: %v; remove temporary directory: %w", err, cleanup)
		}
		return err
	}
	return nil
}
