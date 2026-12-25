package ingest

import (
	"encoding/binary"
	"fmt"
	"math/big"
	"os"
	"slices"
	"syscall"

	"golang.org/x/sys/windows"
)

// Native Windows is only used for local development. Deployment uses Linux containers.
func syncDir(path string) error { return nil }

func openRead(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func fileStamp(path string, file *os.File, info os.FileInfo) (string, error) {
	if file == nil {
		var err error
		file, err = openRead(path)
		if err != nil {
			return "", err
		}
		defer file.Close()
	}
	var st syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &st); err != nil {
		return "", err
	}
	if st.NumberOfLinks != 1 || st.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", nil
	}
	// CPython 3.12+ uses FILE_ID_INFO when supported. The older structure
	// truncates the volume serial number, causing a spurious upload on upgrade.
	var id struct {
		_   [0]uint64
		raw [24]byte
	} // FILE_ID_INFO requires natural alignment.
	if err := windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileIdInfo, &id.raw[0], uint32(len(id.raw))); err == nil {
		return legacyStamp(id.raw, info.Size(), info.ModTime().UnixNano()), nil
	}
	inode := uint64(st.FileIndexHigh)<<32 | uint64(st.FileIndexLow)
	return fmt.Sprintf("(%d, %d, %d, %d, None)", st.VolumeSerialNumber, inode, info.Size(), info.ModTime().UnixNano()), nil
}

func legacyStamp(id [24]byte, size, modified int64) string {
	volume := binary.LittleEndian.Uint64(id[:8])
	slices.Reverse(id[8:])
	inode := new(big.Int).SetBytes(id[8:])
	return fmt.Sprintf("(%d, %d, %d, %d, None)", volume, inode, size, modified)
}
