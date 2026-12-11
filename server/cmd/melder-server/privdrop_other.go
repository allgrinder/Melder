//go:build !linux

package main

func dropPrivileges(string) (string, error) { return "", nil }
