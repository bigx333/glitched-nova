// Package winjob owns Windows child process trees.
package winjob

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// New creates a non-inheritable job. Closing the last handle kills all members,
// including descendants whose immediate parent has already exited.
func New() (windows.Handle, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	return h, nil
}
