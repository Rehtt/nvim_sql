package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/gdamore/tcell/v2"
	"time"
)

// Workers own the cursor until finish runs on the terminal event loop.
type operation struct {
	name   string
	start  time.Time
	ctx    context.Context
	cancel context.CancelFunc
	result chan func()
}

const operationWake tcell.Key = -250

func (w *workbench) operate(name string, work func(context.Context) func()) {
	if w.active != nil || w.stopping {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	op := &operation{name: name, start: time.Now(), ctx: ctx, cancel: cancel, result: make(chan func(), 1)}
	w.active = op
	w.operationStatus()
	w.flashID++
	if w.inlineOperations {
		op.result <- work(ctx)
		w.pollOperation()
		return
	}
	done := make(chan struct{})
	wake := func() { w.app.QueueEvent(tcell.NewEventKey(operationWake, 0, 0)) }
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				wake()
			}
		}
	}()
	go func() { finish := work(ctx); op.result <- finish; close(done); wake() }()
}

func (w *workbench) pollOperation() {
	op := w.active
	if op == nil {
		return
	}
	select {
	case finish := <-op.result:
		w.active = nil
		w.lastOperation = time.Now()
		w.updatePanels()
		finish()
		op.cancel()
	default:
		w.operationStatus()
	}
}
func (w *workbench) operationStatus() {
	op := w.active
	msg := fmt.Sprintf("%s · %d 秒　Ctrl+C 终止", op.name, int(time.Since(op.start)/time.Second))
	if op.ctx.Err() != nil {
		msg = fmt.Sprintf("%s · 正在终止 · %d 秒", op.name, int(time.Since(op.start)/time.Second))
	}
	w.status(msg)
}
func (w *workbench) status(text string) {
	w.footer.SetText(text)
	if w.dialog != nil {
		w.dialog.status.SetText(text)
	}
}
func operationError(prefix string, err error) string {
	if errors.Is(err, context.Canceled) {
		return "已终止"
	}
	return prefix + displayText(err.Error())
}
func (w *workbench) run() error {
	err := w.app.Run()
	w.stopping = true
	w.stopHistoryTimer()
	if op := w.active; op != nil {
		op.cancel()
		finish := <-op.result
		w.active = nil
		finish()
	}
	return err
}
