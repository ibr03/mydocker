package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

const initEnvVar = "MYDOCKER_INIT=1"
const containerIDEnvVar = "MYDOCKER_CONTAINER_ID"
const rootfsPath = "alpine-rootfs"
const cgroupRootPath = "/sys/fs/cgroup/mydocker"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	if os.Getenv("MYDOCKER_INIT") == "1" {
		containerInit()
		return
	}

	switch os.Args[1] {
	case "run":
		containerSetup(os.Args[2:])
	case "ps":
		listContainers()
	default:
		fmt.Printf("Unknown command: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf("Usage:\n")
	fmt.Printf("  %s run [--cpu <percent>] [--mem <limit>] <command> [args...]\n", os.Args[0])
	fmt.Printf("  %s ps\n", os.Args[0])
}

func parseRunArgs(args []string) (cpuPercent int, memLimit string, command string, cmdArgs []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cpu := fs.Int("cpu", 50, "CPU limit as percent of one core (1-100)")
	mem := fs.String("mem", "256M", "Memory limit, e.g. 256M or 1G")

	if err := fs.Parse(args); err != nil {
		os.Exit(1)
	}

	rest := fs.Args()
	if len(rest) < 1 {
		printUsage()
		os.Exit(1)
	}

	return *cpu, *mem, rest[0], rest
}

func containerSetup(args []string) {
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "mydocker needs root to set up cgroups (try: sudo ./mydocker run ...)")
		os.Exit(1)
	}

	cpuPercent, memLimit, _, _ := parseRunArgs(args)

	containerID := fmt.Sprintf("container-%d", os.Getpid())

	cmd := exec.Command(os.Args[0], os.Args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), initEnvVar, containerIDEnvVar+"="+containerID)

	hostUID := currentUID()
	hostGID := currentGID()

	cgroupPath := filepath.Join(cgroupRootPath, containerID)
	cgroupDir := setupCgroups(cgroupPath, cpuPercent, memLimit)
	defer func() {
		cgroupDir.Close()
		if err := os.Remove(cgroupPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to remove cgroup %s: %v\n", cgroupPath, err)
		}
	}()

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUTS | syscall.CLONE_NEWPID | syscall.CLONE_NEWNS |
			syscall.CLONE_NEWUSER | syscall.CLONE_NEWCGROUP,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: hostUID, Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: hostGID, Size: 1},
		},
		GidMappingsEnableSetgroups: false,
		Credential: &syscall.Credential{
			Uid: 0,
			Gid: 0,
		},
		CgroupFD:    int(cgroupDir.Fd()),
		UseCgroupFD: true,
	}

	fmt.Printf("Starting %s...\n", containerID)

	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error running command: %v\n", err)
		os.Exit(1)
	}
}

func listContainers() {
	entries, err := os.ReadDir(cgroupRootPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("No containers running.")
			return
		}
		fmt.Fprintf(os.Stderr, "Error listing containers: %v\n", err)
		os.Exit(1)
	}

	if len(entries) == 0 {
		fmt.Println("No containers running.")
		return
	}

	fmt.Println("CONTAINER ID")
	for _, e := range entries {
		if e.IsDir() {
			fmt.Println(e.Name())
		}
	}
}

func setupCgroups(cgroupPath string, cpuPercent int, memLimit string) *os.File {
	if err := os.MkdirAll(cgroupRootPath, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating cgroup root: %v\n", err)
		os.Exit(1)
	}

	enableControllers("/sys/fs/cgroup/cgroup.subtree_control")
	enableControllers(filepath.Join(cgroupRootPath, "cgroup.subtree_control"))

	if err := os.MkdirAll(cgroupPath, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating container cgroup: %v\n", err)
		os.Exit(1)
	}

	quota := cpuPercent * 1000
	writeCgroupFile(cgroupPath, "cpu.max", fmt.Sprintf("%d 100000", quota))
	writeCgroupFile(cgroupPath, "memory.max", memLimit)
	writeCgroupFile(cgroupPath, "memory.swap.max", "0")

	f, err := os.Open(cgroupPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error opening cgroup dir: %v\n", err)
		os.Exit(1)
	}
	return f
}

func enableControllers(path string) {
	if err := os.WriteFile(path, []byte("+cpu +memory"), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not enable controllers at %s: %v\n", path, err)
	}
}

func writeCgroupFile(dir, filename, value string) {
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", path, err)
		os.Exit(1)
	}
}

func currentUID() int {
	if s := os.Getenv("SUDO_UID"); s != "" {
		if v, err := strconv.Atoi(s); err == nil {
			return v
		}
	}
	return os.Getuid()
}

func currentGID() int {
	if s := os.Getenv("SUDO_GID"); s != "" {
		if v, err := strconv.Atoi(s); err == nil {
			return v
		}
	}
	return os.Getgid()
}

func containerInit() {
	containerID := os.Getenv(containerIDEnvVar)
	if containerID == "" {
		containerID = "mydocker-container"
	}

	if err := syscall.Sethostname([]byte(containerID)); err != nil {
		fmt.Fprintf(os.Stderr, "Error setting hostname: %v\n", err)
		os.Exit(1)
	}

	if err := syscall.Mount("none", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		fmt.Fprintf(os.Stderr, "Error making mounts private: %v\n", err)
		os.Exit(1)
	}

	if err := syscall.Chroot(rootfsPath); err != nil {
		fmt.Fprintf(os.Stderr, "Error chrooting: %v\n", err)
		os.Exit(1)
	}

	if err := os.Chdir("/"); err != nil {
		fmt.Fprintf(os.Stderr, "Error changing directory: %v\n", err)
		os.Exit(1)
	}

	if err := syscall.Mount("proc", "/proc", "proc", 0, ""); err != nil {
		fmt.Fprintf(os.Stderr, "Error mounting /proc: %v\n", err)
		os.Exit(1)
	}

	if err := os.MkdirAll("/sys/fs/cgroup", 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating /sys/fs/cgroup: %v\n", err)
		os.Exit(1)
	}
	if err := syscall.Mount("cgroup2", "/sys/fs/cgroup", "cgroup2", 0, ""); err != nil {
		fmt.Fprintf(os.Stderr, "Error mounting cgroup2: %v\n", err)
		os.Exit(1)
	}

	_, _, command, cmdArgs := parseRunArgs(os.Args[2:])

	if err := syscall.Exec(command, cmdArgs, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "Error executing command: %v\n", err)
		os.Exit(1)
	}
}
