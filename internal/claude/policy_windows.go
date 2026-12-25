package claude

import (
	"errors"
	"fmt"
	"syscall"
)

func checkRegistry() error {
	name, err := syscall.UTF16PtrFromString(`SOFTWARE\Policies\ClaudeCode`)
	if err != nil {
		return err
	}
	for _, root := range []syscall.Handle{syscall.HKEY_LOCAL_MACHINE, syscall.HKEY_CURRENT_USER} {
		for _, view := range []uint32{syscall.KEY_WOW64_64KEY, syscall.KEY_WOW64_32KEY} {
			var key syscall.Handle
			err := syscall.RegOpenKeyEx(root, name, 0, syscall.KEY_READ|view, &key)
			if err == nil {
				syscall.RegCloseKey(key)
				return fmt.Errorf("Claude Code managed registry policy is present")
			}
			if !errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
				return fmt.Errorf("cannot inspect Claude Code managed registry policy: %w", err)
			}
		}
	}
	return nil
}
