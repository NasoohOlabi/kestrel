package main

import (
	"log"
	"os"
	"syscall"
)

// Railway mounts /data as root. Drop privileges before opening any listener.
func init() {
	if os.Geteuid() != 0 || os.Getenv("STATE_FILE") != "/data/kestrel.json" {
		return
	}
	for _, step := range []func() error{
		func() error { return os.Chown("/data", 65532, 65532) },
		func() error { return syscall.Setgroups(nil) },
		func() error { return syscall.Setgid(65532) },
		func() error { return syscall.Setuid(65532) },
	} {
		if err := step(); err != nil {
			log.Fatal(err)
		}
	}
	log.Print("volume ready, running as uid ", os.Geteuid())
}
