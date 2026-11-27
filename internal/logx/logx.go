// Package logx 提供按大小滚动的文件日志（设计文档 §9.2）。
//
// 绝不记录：访问令牌、Authorization 头、私钥、口令、client secret、代理密码。
// 调用方只应传入状态、ID、路径、错误摘要这类信息。
package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultMaxSize = 2 << 20 // 单文件 2 MB
	defaultKeep    = 3       // 保留 3 个文件（当前 + 2 个历史）
)

// Logger 是并发安全的滚动日志。零值不可用，用 Open 创建；nil 的 Logger 可安全调用（什么都不做）。
type Logger struct {
	mu      sync.Mutex
	path    string
	f       *os.File
	size    int64
	maxSize int64
	keep    int
}

// Open 打开（或创建）日志文件。目录不存在时自动创建。
func Open(path string) (*Logger, error) {
	l := &Logger{path: path, maxSize: defaultMaxSize, keep: defaultKeep}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Logger) open() error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

// Printf 写一行日志，自动加时间戳。
func (l *Logger) Printf(format string, args ...any) {
	if l == nil {
		return
	}
	line := time.Now().Format("2006-01-02 15:04:05.000") + " " + fmt.Sprintf(format, args...) + "\r\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	if l.size+int64(len(line)) > l.maxSize {
		l.rotate()
		if l.f == nil {
			return
		}
	}
	n, _ := l.f.WriteString(line)
	l.size += int64(n)
}

// rotate 把 app.log → app.1.log → app.2.log，最旧的丢弃。
func (l *Logger) rotate() {
	l.f.Close()
	l.f = nil
	ext := filepath.Ext(l.path)
	base := l.path[:len(l.path)-len(ext)]
	name := func(i int) string { return fmt.Sprintf("%s.%d%s", base, i, ext) }
	os.Remove(name(l.keep - 1))
	for i := l.keep - 2; i >= 1; i-- {
		os.Rename(name(i), name(i+1))
	}
	os.Rename(l.path, name(1))
	l.open() // 失败时 l.f 保持 nil，之后的日志被丢弃，不影响主流程
}

// Close 关闭日志文件。
func (l *Logger) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}
