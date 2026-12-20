//go:build !darwin || !cgo

package providers

func SaveKey(account, key string) error { return ErrKeychain }
