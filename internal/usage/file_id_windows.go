package usage

import (
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

func usageFileID(file *os.File, _ fs.FileInfo) string {
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info) != nil {
		return ""
	}
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	return fmt.Sprintf("%d/%d", info.VolumeSerialNumber, index)
}
