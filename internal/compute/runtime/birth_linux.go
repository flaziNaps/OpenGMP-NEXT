package runtime

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// 创建子进程只执行一次 mkdirat。仅接受内核为本进程在已标记根上
// 报告的创建事件，使用目标文件句柄（ext4 包含 inode 代次），
// 不能用父目录句柄或随后按名称查到的身份代替。
type birthHandle struct {
	Type int32
	Data []byte
}

func watchBirth(root int) (int, error) {
	fd, err := unix.FanotifyInit(unix.FAN_CLOEXEC|unix.FAN_NONBLOCK|unix.FAN_REPORT_DFID_NAME_TARGET, unix.O_RDONLY)
	if err != nil {
		return -1, err
	}
	if err = unix.FanotifyMark(fd, unix.FAN_MARK_ADD|unix.FAN_MARK_ONLYDIR, unix.FAN_CREATE|unix.FAN_ONDIR, root, "."); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func readBirth(fd int) (*birthHandle, error) {
	var buf [4096]byte
	for {
		n, err := unix.Read(fd, buf[:])
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for events := buf[:n]; len(events) > 0; {
			var event unix.FanotifyEventMetadata
			size, err := binary.Decode(events, binary.NativeEndian, &event)
			end := int(event.Event_len)
			if err != nil || event.Vers != unix.FANOTIFY_METADATA_VERSION || int(event.Metadata_len) != size || end <= size || end > len(events) || event.Mask&unix.FAN_Q_OVERFLOW != 0 {
				return nil, ErrUnsafe
			}
			// 其他句柄可以同时在根上发布清理记录。
			if event.Pid == int32(os.Getpid()) && event.Mask == unix.FAN_CREATE|unix.FAN_ONDIR {
				return targetHandle(events[size:end])
			}
			events = events[end:]
		}
	}
}

// fanotify_event_info_fid 依次包含信息头、文件系统标识和变长 file_handle。
// 内核不保证各信息记录的顺序。
func targetHandle(records []byte) (*birthHandle, error) {
	order := binary.NativeEndian
	var target *birthHandle
	named := false
	for len(records) > 0 {
		if len(records) < 20 {
			return nil, ErrUnsafe
		}
		size := int(order.Uint16(records[2:]))
		length := int(order.Uint32(records[12:]))
		if size > len(records) || length <= 0 || length > size-20 {
			return nil, ErrUnsafe
		}
		switch records[0] {
		case unix.FAN_EVENT_INFO_TYPE_DFID_NAME:
			if named || !bytes.HasPrefix(records[20+length:size], []byte(prepareSlot+"\x00")) {
				return nil, ErrUnsafe
			}
			named = true
		case unix.FAN_EVENT_INFO_TYPE_FID:
			if target != nil {
				return nil, ErrUnsafe
			}
			target = &birthHandle{Type: int32(order.Uint32(records[16:])), Data: records[20 : 20+length]}
		default:
			return nil, ErrUnsafe
		}
		records = records[size:]
	}
	if !named || target == nil {
		return nil, ErrUnsafe
	}
	return target, nil
}

func (h *birthHandle) verify(fd int) error {
	got, _, err := unix.NameToHandleAt(fd, ".", 0)
	if err != nil {
		return err
	}
	if h.Type != got.Type() || !bytes.Equal(h.Data, got.Bytes()) {
		return ErrUnsafe
	}
	return nil
}
