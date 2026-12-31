package systemimage

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	bootDir              = "/boot"
	loaderDevicePartUUID = "/sys/firmware/efi/efivars/LoaderDevicePartUUID-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f"
	partUUIDDir          = "/dev/disk/by-partuuid/"
)

var partitionUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// bootSyncOps lets tests check the flush without touching host filesystems or disks.
type bootSyncOps struct {
	open                 func(string, int, uint32) (int, error)
	syncfs, fsync, close func(int) error
	sync                 func()
	readFile             func(string) ([]byte, error)
	stat                 func(string, *unix.Stat_t) error
	fstat                func(int, *unix.Stat_t) error
}

func (ops bootSyncOps) syncAndFlushESP(journal *log.Logger) error {
	// bootc can mount the ESP privately, so /boot may not refer to it.
	// Drain system-wide filesystem and block-device writeback before the
	// final device cache flush. Linux sync(2) has no error return.
	ops.sync()

	path, dev, err := ops.findESPDevice()
	if err != nil {
		// bootc also supports configurations where the loader does not publish
		// this identity. Preserve the existing reply contract, but do not claim
		// a device flush or guess which disk to open.
		journal.Printf("system image rollback: boot device cache flush skipped: %v", err)
		return nil
	}
	return ops.flushDevice(path, dev)
}

func (ops bootSyncOps) flushBootDir() error {
	// O_PATH would open the automount itself without triggering the mount.
	fd, err := ops.open(bootDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open /boot: %w", err)
	}

	var syncErr, flushErr, closeErr error
	if err := ops.syncfs(fd); err != nil {
		syncErr = fmt.Errorf("syncfs /boot: %w", err)
	}
	// On FAT, syncfs writes back the filesystem but does not flush the
	// device cache. Attempt fsync even if syncfs reported a writeback error.
	if err := ops.fsync(fd); err != nil {
		flushErr = fmt.Errorf("fsync /boot: %w", err)
	}
	if err := ops.close(fd); err != nil {
		closeErr = fmt.Errorf("close /boot: %w", err)
	}
	return errors.Join(syncErr, flushErr, closeErr)
}

func (ops bootSyncOps) findESPDevice() (string, uint64, error) {
	// The boot loader records the booted ESP's GPT PARTUUID. bootc uses
	// this identity on Snow, independently of where the ESP is mounted.
	data, err := ops.readFile(loaderDevicePartUUID)
	if err != nil {
		return "", 0, fmt.Errorf("read LoaderDevicePartUUID: %w", err)
	}
	uuid, err := parseLoaderDevicePartUUID(data)
	if err != nil {
		return "", 0, err
	}
	path := partUUIDDir + uuid
	var st unix.Stat_t
	if err := ops.stat(path, &st); err != nil {
		return "", 0, fmt.Errorf("resolve ESP by PARTUUID: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return "", 0, errors.New("ESP PARTUUID does not name a block device")
	}
	return path, st.Rdev, nil
}

func parseLoaderDevicePartUUID(data []byte) (string, error) {
	// efivarfs prefixes the UTF-16LE string with four bytes of EFI attributes.
	const attributes, uuidLen = 4, 36
	if len(data) == attributes+2*uuidLen+2 && data[len(data)-2] == 0 && data[len(data)-1] == 0 {
		data = data[:len(data)-2]
	}
	invalid := errors.New("invalid LoaderDevicePartUUID")
	if len(data) != attributes+2*uuidLen {
		return "", invalid
	}
	var ascii [uuidLen]byte
	for i := range ascii {
		if data[attributes+2*i+1] != 0 {
			return "", invalid
		}
		ascii[i] = data[attributes+2*i]
	}
	if !partitionUUID.Match(ascii[:]) {
		return "", invalid
	}
	return strings.ToLower(string(ascii[:])), nil
}

func (ops bootSyncOps) flushDevice(path string, dev uint64) error {
	fd, err := ops.open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open boot block device: %w", err)
	}
	var st unix.Stat_t
	var flushErr, closeErr error
	switch err := ops.fstat(fd, &st); {
	case err != nil:
		flushErr = fmt.Errorf("inspect boot block device: %w", err)
	case st.Mode&unix.S_IFMT != unix.S_IFBLK || st.Rdev != dev:
		flushErr = errors.New("boot block device changed before opening")
	default:
		if err := ops.fsync(fd); err != nil {
			flushErr = fmt.Errorf("fsync boot block device: %w", err)
		}
	}
	if err := ops.close(fd); err != nil {
		closeErr = fmt.Errorf("close boot block device: %w", err)
	}
	return errors.Join(flushErr, closeErr)
}
