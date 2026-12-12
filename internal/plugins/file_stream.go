package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"syscall"

	"github.com/tetratelabs/wazero/api"

	"piped/internal/capacity"
	"piped/pluginapi"
)

const (
	maxFileChunk         = 1024 * 1024
	maxFileCalls         = 65568
	maxFileTransferBytes = int64(2) * maxFileBytes
)

type fileHandle struct {
	Handle uint32 `json:"handle"`
	Size   int64  `json:"size"`
}

type fileStream struct {
	file      *os.File
	name      string
	temporary string
	position  int64
	limit     int64
	failed    bool
}

func (call *invocation) closeStream(handle uint32) error {
	stream := call.streams[handle]
	if stream == nil {
		return errStorage
	}
	delete(call.streams, handle)
	if call.staging == stream {
		call.staging = nil
	}
	return stream.close(call.entry.storage)
}

func (stream *fileStream) close(root *os.Root) error {
	var err error
	if stream.file != nil {
		err = stream.file.Close()
	}
	if stream.temporary != "" {
		removeErr := root.Remove(stream.temporary)
		if err == nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = removeErr
		}
	}
	return err
}

func (call *invocation) closeStreams() {
	clear(call.fileBuffer)
	for handle := range call.streams {
		_ = call.closeStream(handle)
	}
}

func storageStreamControl(ctx context.Context, call *invocation, method string, input json.RawMessage) (any, error) {
	if method == "storage.open-read" || method == "storage.open-write" {
		var request struct {
			Name string `json:"name"`
		}
		if err := decode(input, &request); err != nil {
			return nil, err
		}
		return openFileStream(call, request.Name, method == "storage.open-write")
	}
	var request struct {
		Handle uint32 `json:"handle"`
	}
	if err := decode(input, &request); err != nil {
		return nil, err
	}
	stream := call.streams[request.Handle]
	if stream == nil {
		return nil, errStorage
	}
	writable := stream.temporary != ""
	wantWrite := method != "storage.close-read"
	if writable != wantWrite {
		return nil, errStorage
	}
	if method != "storage.commit-write" {
		return nil, call.closeStream(request.Handle)
	}
	defer call.closeStream(request.Handle)
	return nil, commitFileStream(ctx, call, stream)
}

func commitFileStream(ctx context.Context, call *invocation, stream *fileStream) error {
	if stream.failed || ctx.Err() != nil {
		return errStorage
	}
	files, total, err := storageFiles(call.entry.storage, stream.temporary)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(files, func(f pluginapi.FileInfo) bool { return f.Name == stream.name })
	if index >= 0 {
		total -= files[index].Size
	} else if len(files) >= maxStorageFiles {
		return errStorage
	}
	if total+stream.position > maxStorageBytes {
		return errStorage
	}
	if err := stream.file.Sync(); err != nil {
		return err
	}
	if err := stream.file.Close(); err != nil {
		stream.file = nil
		return err
	}
	stream.file = nil
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := call.entry.storage.Rename(stream.temporary, stream.name); err != nil {
		return err
	}
	stream.temporary = ""
	return syncDirectory(call.entry.storage)
}

func openFileStream(call *invocation, name string, writable bool) (fileHandle, error) {
	if len(call.streams) >= 2 || writable && call.staging != nil {
		return fileHandle{}, errStorage
	}
	stream, err := openStorageFile(call, name, writable)
	if err != nil {
		return fileHandle{}, err
	}
	if call.streams == nil {
		call.streams = make(map[uint32]*fileStream)
	}
	call.nextHandle++
	call.streams[call.nextHandle] = stream
	if writable {
		call.staging = stream
	}
	return fileHandle{Handle: call.nextHandle, Size: stream.limit}, nil
}

func openStorageFile(call *invocation, name string, writable bool) (*fileStream, error) {
	if !fileName.MatchString(name) {
		return nil, errStorage
	}
	files, total, err := storageFiles(call.entry.storage, call.stagingName())
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(files, func(f pluginapi.FileInfo) bool { return f.Name == name })
	stream := &fileStream{name: name}
	if writable {
		if index >= 0 {
			total -= files[index].Size
		} else if len(files) >= maxStorageFiles {
			return nil, errStorage
		}
		stream.limit = maxStorageBytes - total
		stream.file, stream.temporary, err = temporaryFile(call.entry.storage)
	} else {
		if index < 0 {
			return nil, os.ErrNotExist
		}
		stream.file, err = call.entry.storage.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err == nil {
			var info os.FileInfo
			info, err = stream.file.Stat()
			if err == nil {
				if !privateRegular(info) || info.Size() > maxFileBytes {
					err = errStorage
				} else {
					stream.limit = info.Size()
				}
			}
		}
	}
	if err != nil {
		if stream.file != nil {
			_ = stream.file.Close()
		}
		return nil, err
	}
	return stream, nil
}

func (call *invocation) stagingName() string {
	if call.staging != nil {
		return call.staging.temporary
	}
	return ""
}

// file_io transfers raw chunks without allocating a whole file or encoding it as
// JSON. Operation 1 reads and operation 2 writes. Handles belong to one invocation.
func (m *Manager) fileIO(ctx context.Context, module api.Module, operation, handle, pointer, length uint32) (result int32) {
	call, ok := ctx.Value(invocationKey{}).(*invocation)
	if !ok || call.connectionTest || call.preview && operation != 1 {
		return -1
	}
	stream := call.streams[handle]
	// A raw caller can bypass the SDK's failed-write flag. Keep the invariant
	// at the host boundary for every rejected write, including validation errors.
	defer func() {
		if stream != nil && result < 0 && operation == 2 && stream.temporary != "" {
			stream.failed = true
		}
	}()
	if call.fileCalls >= maxFileCalls {
		return -1
	}
	call.fileCalls++
	if stream == nil {
		return -1
	}
	memory := module.Memory()
	if length > maxFileChunk || ctx.Err() != nil || stream.failed || memory == nil {
		return -1
	}
	writable := stream.temporary != ""
	if operation != 1 && operation != 2 || (operation == 2) != writable {
		return -1
	}
	capability := "storage:read"
	if writable {
		capability = "storage:write"
	}
	if !slices.Contains(call.entry.Manifest.Capabilities, capability) {
		return -1
	}
	if _, ok := memory.Read(pointer, length); !ok {
		return -1
	}
	if m.authorizeStorage(ctx, call, writable) != nil || ctx.Err() != nil {
		return -1
	}
	if length == 0 || !writable && stream.position == stream.limit {
		return 0
	}
	if !writable && int64(length) > stream.limit-stream.position {
		length = uint32(stream.limit - stream.position) // #nosec G115 -- The nonnegative remaining size is smaller than the already bounded 1 MiB request.
	}
	if int64(length) > maxFileTransferBytes-call.fileBytes {
		return -1
	}
	if writable && int64(length) > stream.limit-stream.position {
		return -1
	}
	if call.fileBuffer == nil {
		call.fileBuffer = make([]byte, maxFileChunk)
	}
	buffer := call.fileBuffer[:length]
	if writable {
		data, ok := memory.Read(pointer, length)
		if !ok {
			return -1
		}
		copy(buffer, data)
	}
	// Filesystem calls never retain a view into guest memory. A cancelled module
	// may close while an operating-system read or write is in progress.
	var count int
	var err error
	if writable {
		guarded := capacity.Inherit(ctx, m.ctx)
		if capacity.Check(guarded) != nil || capacity.RequireSpace(guarded, call.entry.storage.Name(), uint64(length)) != nil {
			stream.failed = true
			return -1
		}
		count, err = stream.file.Write(buffer)
	} else {
		count, err = stream.file.Read(buffer)
		if count > 0 && !memory.Write(pointer, buffer[:count]) {
			stream.failed = true
			return -1
		}
	}
	stream.position += int64(count)
	call.fileBytes += int64(count)
	if ctx.Err() != nil || err != nil && !errors.Is(err, io.EOF) ||
		writable && count != len(buffer) || !writable && count == 0 && stream.position < stream.limit {
		stream.failed = true
		return -1
	}
	return int32(count) // #nosec G115 -- os.File Read/Write returns at most the bounded 1 MiB buffer length.
}
