package ui

import (
	"fmt"

	"github.com/lxn/walk"

	"boxbrowser/internal/transfer"
)

// 传输面板的列号。
const (
	colXferName = iota
	colXferState
	colXferPct
	colXferSize
	colXferSpeed
	colXferDest
)

// transferModel 是传输面板的模型，内容是传输队列的快照。
type transferModel struct {
	walk.TableModelBase
	tasks []transfer.Task
}

func (m *transferModel) RowCount() int { return len(m.tasks) }

func (m *transferModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.tasks) {
		return ""
	}
	t := &m.tasks[row]
	switch col {
	case colXferName:
		return t.Name
	case colXferState:
		return transferStateText(*t)
	case colXferPct:
		return progressText(t)
	case colXferSize:
		if t.State == transfer.StateRunning {
			return formatSize(t.Done) + " / " + formatSize(t.Size)
		}
		return formatSize(t.Size)
	case colXferSpeed:
		if t.State == transfer.StateRunning {
			return formatSpeed(t.Speed)
		}
		return ""
	case colXferDest:
		return t.Dest
	}
	return ""
}

func progressText(t *transfer.Task) string {
	switch t.State {
	case transfer.StateDone:
		return "100%"
	case transfer.StateQueued:
		return ""
	}
	if t.Size <= 0 {
		return ""
	}
	pct := float64(t.Done) * 100 / float64(t.Size)
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("%.0f%%", pct)
}

// progressFraction 返回 0–1 的进度，用于在“进度”列画进度条；不适用时返回 -1。
func (m *transferModel) progressFraction(row int) float64 {
	if row < 0 || row >= len(m.tasks) {
		return -1
	}
	t := &m.tasks[row]
	switch t.State {
	case transfer.StateDone:
		return 1
	case transfer.StateRunning:
		if t.Size > 0 {
			f := float64(t.Done) / float64(t.Size)
			if f > 1 {
				f = 1
			}
			return f
		}
		return 0
	}
	return -1
}

// update 用新的快照刷新。任务数量不变时只重绘各行，保留选中状态和滚动位置。
func (m *transferModel) update(tasks []transfer.Task) {
	sameShape := len(tasks) == len(m.tasks)
	if sameShape {
		for i := range tasks {
			if tasks[i].ID != m.tasks[i].ID {
				sameShape = false
				break
			}
		}
	}
	m.tasks = tasks
	if !sameShape {
		m.PublishRowsReset()
	} else if len(tasks) > 0 {
		m.PublishRowsChanged(0, len(tasks)-1)
	}
}

func (m *transferModel) taskAt(row int) *transfer.Task {
	if row < 0 || row >= len(m.tasks) {
		return nil
	}
	return &m.tasks[row]
}
