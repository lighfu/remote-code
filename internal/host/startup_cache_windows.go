package host

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func startupFileIdentity(f *os.File, _ os.FileInfo) (string, int64, bool) {
	var id windows.ByHandleFileInformation
	h := windows.Handle(f.Fd())
	if windows.GetFileInformationByHandle(h, &id) != nil {
		return "", 0, false
	}
	// FILE_BASIC_INFO.ChangeTime also changes on a same-size rewrite followed
	// by restoring the previous last-write timestamp.
	var basic struct {
		Creation, Access, Write, Change int64
		Attributes, Padding             uint32
	}
	if windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) != nil {
		return "", 0, false
	}
	return fmt.Sprintf("%x-%x-%x-%x", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow, basic.Creation), basic.Change, true
}
