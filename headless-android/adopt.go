// adopt starts a command in a new session, detached from the calling terminal.
// Designed for static Linux builds, including Android ARMv7 devices.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const workerMode = "__adopt_worker"

func main() {
	if len(os.Args) > 1 && os.Args[1] == workerMode {
		workerMain(os.Args[2:])
		return
	}
	if err := launcherMain(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "adopt:", err)
		os.Exit(1)
	}
}

func launcherMain(args []string) error {
	fs := flag.NewFlagSet("adopt", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	logPath := fs.String("log", "", "append command output to this file (default: /data/local/tmp/adopt-TIMESTAMP.log)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	commandArgs := fs.Args()
	if len(commandArgs) == 0 || commandArgs[0] == "--help" || commandArgs[0] == "-h" {
		printUsage()
		return nil
	}

	commandPath, err := exec.LookPath(commandArgs[0])
	if err != nil {
		return fmt.Errorf("cannot find command %q in PATH: %w", commandArgs[0], err)
	}
	commandPath, err = filepath.Abs(commandPath)
	if err != nil {
		return fmt.Errorf("resolve command path: %w", err)
	}

	if *logPath == "" {
		*logPath = fmt.Sprintf("/data/local/tmp/adopt-%s.log", time.Now().Format("20060102-150405.000000000"))
	}
	if err := os.MkdirAll(filepath.Dir(*logPath), 0755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	logFile, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("open log file %q: %w", *logPath, err)
	}
	_ = logFile.Chmod(0600)

	self, err := os.Executable()
	if err != nil {
		logFile.Close()
		return fmt.Errorf("locate adopt executable: %w", err)
	}

	workerArgs := []string{workerMode, commandPath}
	workerArgs = append(workerArgs, commandArgs[1:]...)
	cmd := exec.Command(self, workerArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		logFile.Close()
		return fmt.Errorf("open %s for detached stdin: %w", os.DevNull, err)
	}
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = os.Environ()

	if err := cmd.Start(); err != nil {
		devNull.Close()
		logFile.Close()
		return fmt.Errorf("start detached process: %w", err)
	}
	_ = devNull.Close()
	pid := cmd.Process.Pid
	releaseErr := cmd.Process.Release()
	closeErr := logFile.Close()

	fmt.Printf("Adopted process started.\nPID: %d\nLog: %s\n", pid, *logPath)
	if releaseErr != nil {
		return fmt.Errorf("process started (PID %d), but release failed: %w", pid, releaseErr)
	}
	if closeErr != nil {
		return fmt.Errorf("process started (PID %d), but closing parent log handle failed: %w", pid, closeErr)
	}
	return nil
}

func workerMain(args []string) {
	if len(args) < 1 {
		os.Exit(125)
	}
	target := args[0]
	argv := append([]string{target}, args[1:]...)
	if err := syscall.Exec(target, argv, os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "adopt worker: exec failed:", err)
		os.Exit(127)
	}
}

func printUsage() {
	fmt.Println(`Usage:
  adopt [--log /path/to/file.log] command [arguments...]

Examples:
  adopt ping google.com
  adopt --log /data/local/tmp/web.log /system/bin/sh -c 'while true; do date; sleep 5; done'

The command runs in a new session, with stdin detached and stdout/stderr
appended to a private log file. This is not a service manager: it does not
restart a command if it exits.`)
}
