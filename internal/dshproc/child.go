package dshproc

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// dshChild 保存已启动的 dsh 子进程、日志输出流及其对应的底层日志文件。
// closeOut 停止读取输出流（排空已有字节后返回 EOF），但不会删除 logPath；
// removeLog 仅在子进程确认退出后调用，热交接 Detach 时保留 logPath 供新壳接管。
type dshChild struct {
	cmd       *exec.Cmd
	out       io.Reader
	logPath   string
	closeOut  func()
	removeLog func()
}

// fileTailReader 持续从正在被子进程写入的日志文件读取新增内容；
// 调用 Close() 后不再阻塞等待新数据，但在返回 io.EOF 前会尽量读完文件里已有的残余字节，
// 避免快速退出的子进程漏读最后几行输出。
type fileTailReader struct {
	f         *os.File
	stop      chan struct{}
	closeOnce sync.Once
}

func newFileTailReader(path string) (*fileTailReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &fileTailReader{
		f:    f,
		stop: make(chan struct{}),
	}, nil
}

func (r *fileTailReader) Read(p []byte) (int, error) {
	for {
		n, err := r.f.Read(p)
		if n > 0 {
			return n, nil
		}
		if err != io.EOF {
			return 0, err
		}
		select {
		case <-r.stop:
			// 再次尝试排空退出前写入的末尾字节，避免丢失短生命周期进程的最后一行输出。
			if n2, err2 := r.f.Read(p); n2 > 0 {
				return n2, nil
			} else if err2 != nil && err2 != io.EOF {
				return 0, err2
			}
			_ = r.f.Close()
			return 0, io.EOF
		default:
		}
		select {
		case <-r.stop:
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (r *fileTailReader) Close() {
	r.closeOnce.Do(func() {
		close(r.stop)
	})
}

func createChildLogFile() (*os.File, string, error) {
	f, err := os.CreateTemp("", "dsh-desktop-child-*.log")
	if err != nil {
		return nil, "", err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, "", err
	}
	return f, f.Name(), nil
}
