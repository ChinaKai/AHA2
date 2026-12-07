//go:build !linux && !darwin && !windows

package selfupdate

import "errors"

func platformInstaller(_, _, _ string) (installer, string) {
	return nil, "当前平台不支持一键升级。"
}

func RunWorker(_ []string) error {
	return errors.New("self-update worker is unavailable on this platform")
}
