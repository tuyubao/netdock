package health

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FileReader reads a file. Tests inject a fake /proc.
type FileReader interface {
	ReadFile(name string) ([]byte, error)
}

// ProcListenerInspector inspects the host listening sockets through
// /proc/net/tcp and /proc/net/tcp6 and resolves their owner process through
// /proc/<pid>/fd. Ownership resolution requires permission to read the
// core process file descriptors; without it the inspection fails closed.
type ProcListenerInspector struct {
	// Files reads /proc; nil reads the real filesystem.
	Files FileReader
	// Root is the /proc mount point; empty means "/proc".
	Root string
}

// List returns the listening sockets with their owner PIDs.
func (i *ProcListenerInspector) List(ctx context.Context) ([]Listener, error) {
	root := i.Root
	if root == "" {
		root = "/proc"
	}
	files := i.Files
	readFile := os.ReadFile
	if files != nil {
		readFile = files.ReadFile
	}

	content, err := readFile(filepath.Join(root, "net", "tcp"))
	if err != nil {
		return nil, fmt.Errorf("health: read the TCP table: %w", err)
	}
	listeners := parseProcNetTCP(content, false)
	if content6, err := readFile(filepath.Join(root, "net", "tcp6")); err == nil {
		listeners = append(listeners, parseProcNetTCP(content6, true)...)
	}

	owners, err := socketOwners(root)
	if err != nil {
		return nil, fmt.Errorf("health: resolve socket owners: %w", err)
	}
	for index := range listeners {
		listeners[index].OwnerPID = owners[listeners[index].socketInode]
	}
	return listeners, nil
}

// parseProcNetTCP parses a /proc/net/tcp[6] table and returns its LISTEN
// sockets. Only inodes are populated; ownership is resolved separately.
func parseProcNetTCP(content []byte, ipv6 bool) []Listener {
	var listeners []Listener
	lines := strings.Split(string(content), "\n")
	for index, line := range lines {
		if index == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		if fields[3] != "0A" {
			continue
		}
		address, port, ok := parseProcAddress(fields[1], ipv6)
		if !ok {
			continue
		}
		listener := Listener{Address: address, Port: port, Listening: true}
		uid, err := strconv.ParseUint(fields[7], 10, 32)
		if err != nil {
			continue
		}
		listener.OwnerUID = uint32(uid)
		listener.socketInode = fields[9]
		listeners = append(listeners, listener)
	}
	return listeners
}

// ProcessUID reads the effective UID of one process from procfs. Unlike its
// fd directory, status is readable across the dedicated netdock/xray service
// accounts on supported deployment hosts.
func (i *ProcListenerInspector) ProcessUID(ctx context.Context, pid int) (uint32, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("health: invalid process PID")
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	default:
	}
	root := i.Root
	if root == "" {
		root = "/proc"
	}
	readFile := os.ReadFile
	if i.Files != nil {
		readFile = i.Files.ReadFile
	}
	content, err := readFile(filepath.Join(root, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, fmt.Errorf("health: read process status: %w", err)
	}
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "Uid:"))
		if len(fields) < 2 {
			break
		}
		uid, parseErr := strconv.ParseUint(fields[1], 10, 32)
		if parseErr != nil || uid == 0 {
			break
		}
		return uint32(uid), nil
	}
	return 0, fmt.Errorf("health: process effective UID is unavailable")
}

// parseProcAddress parses the "HEXADDR:HEXPORT" local address column.
func parseProcAddress(value string, ipv6 bool) (string, uint32, bool) {
	addressPart, portPart, ok := strings.Cut(value, ":")
	if !ok {
		return "", 0, false
	}
	port, err := strconv.ParseUint(portPart, 16, 16)
	if err != nil {
		return "", 0, false
	}
	raw, err := hex.DecodeString(addressPart)
	if err != nil {
		return "", 0, false
	}
	if ipv6 {
		if len(raw) != 16 {
			return "", 0, false
		}
		// The kernel prints each 32-bit word in host byte order.
		for word := 0; word < 4; word++ {
			start := word * 4
			raw[start], raw[start+3] = raw[start+3], raw[start]
			raw[start+1], raw[start+2] = raw[start+2], raw[start+1]
		}
		return net.IP(raw).String(), uint32(port), true
	}
	if len(raw) != 4 {
		return "", 0, false
	}
	return net.IPv4(raw[3], raw[2], raw[1], raw[0]).String(), uint32(port), true
}

// socketOwners maps socket inodes to the PID that holds them.
func socketOwners(root string) (map[string]int, error) {
	owners := map[string]int{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := filepath.Join(root, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			// Most processes belong to other users; skipping them is fine
			// as long as the core process is readable.
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := parseSocketLink(link)
			if !ok {
				continue
			}
			owners[inode] = pid
		}
	}
	return owners, nil
}

// parseSocketLink extracts the inode of a "socket:[inode]" link.
func parseSocketLink(link string) (string, bool) {
	const prefix = "socket:["
	if !strings.HasPrefix(link, prefix) || !strings.HasSuffix(link, "]") {
		return "", false
	}
	inode := strings.TrimSuffix(strings.TrimPrefix(link, prefix), "]")
	if inode == "" {
		return "", false
	}
	return inode, true
}
