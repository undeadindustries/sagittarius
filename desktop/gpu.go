package main

import (
	"fmt"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// linuxGPUEnv lets Linux users override WebKitGTK hardware acceleration
// without rebuilding. Wails already disables the DMA-BUF renderer when it
// detects NVIDIA's proprietary driver, which fixes the common blank-window
// case, so the default stays at Wails' own choice. The override exists for the
// long tail (VMs, remote X, broken Mesa) where only software rendering works.
const linuxGPUEnv = "SAGITTARIUS_LINUX_GPU"

// parseLinuxGPUPolicy maps an override value to a Wails GPU policy. An empty
// value keeps Wails' default (ok=false). Unknown values are an error so a typo
// is reported instead of silently ignored.
func parseLinuxGPUPolicy(raw string) (policy application.WebviewGpuPolicy, ok bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return application.WebviewGpuPolicyAlways, false, nil
	case "always", "on":
		return application.WebviewGpuPolicyAlways, true, nil
	case "ondemand", "on-demand":
		return application.WebviewGpuPolicyOnDemand, true, nil
	case "never", "off", "software":
		return application.WebviewGpuPolicyNever, true, nil
	default:
		return application.WebviewGpuPolicyAlways, false,
			fmt.Errorf("%s=%q: want always, ondemand, or never", linuxGPUEnv, raw)
	}
}
