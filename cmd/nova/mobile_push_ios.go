//go:build ios

package main

func connectPhonePush(*phonePush) bool { return false }

func onPushArrived(func(pushedMessage)) {}

func onPushOpened(func(link string)) {}
