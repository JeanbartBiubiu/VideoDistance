//go:build !windows

package desktop

import "errors"

func OpenFileDialog(title string, filterPairs ...string) (string, error) {
	return "", errors.New("当前系统不支持原生文件弹窗，请直接输入路径")
}

func SaveFileDialog(title, defaultName, defExt string, filterPairs ...string) (string, error) {
	return "", errors.New("当前系统不支持原生保存弹窗")
}
