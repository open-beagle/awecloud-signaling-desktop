//go:build !darwin

package app

func allowAutomaticDNSElevation() bool { return true }
