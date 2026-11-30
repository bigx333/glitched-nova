//go:build !darwin || ios

package thread

// haptic does nothing where there is no Force Touch trackpad haptic engine.
func haptic() {}

// hapticBump does nothing where there is no Force Touch trackpad haptic engine.
func hapticBump() {}
