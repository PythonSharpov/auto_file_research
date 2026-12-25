package ingest

import (
	"fmt"
	"os"
	"syscall"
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
	inode := uint64(st.FileIndexHigh)<<32 | uint64(st.FileIndexLow)
	return fmt.Sprintf("(%d, %d, %d, %d, None)", st.VolumeSerialNumber, inode, info.Size(), info.ModTime().UnixNano()), nil
}
