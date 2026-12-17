//go:build !windows

package main

import (
	"errors"
	"log"
	"os"
	"os/exec"
)

func hideWindow(c *exec.Cmd) {}

func openPath(p string) error { log.Println("open:", p); return nil }

func showInFolder(p string) error { log.Println("show:", p); return nil }

func showToast(title, body, launch, pdfURL string, sound bool) error {
	log.Printf("toast: %s | %s", title, body)
	return nil
}

// Bản không phải Windows (chỉ để thử): MAVACH_PICK_DIR giả lập kết quả hộp thoại ("CANCEL" = hủy).
func pickFolder(start, desc string) (string, bool, error) {
	switch v := os.Getenv("MAVACH_PICK_DIR"); v {
	case "":
		return "", false, errors.New("không có hộp thoại chọn thư mục")
	case "CANCEL":
		return "", true, nil
	default:
		return v, false, nil
	}
}

func killTree(c *exec.Cmd) {
	if c != nil && c.Process != nil {
		c.Process.Kill()
	}
}
