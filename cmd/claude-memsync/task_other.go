//go:build !windows

package main

// On Linux and macOS we use kardianos/service with the UserService option,
// which generates a systemd user unit (~/.config/systemd/user/) on Linux
// and a launchd plist (~/Library/LaunchAgents/) on macOS. The unit/plist
// runs in the user's session — full access to their credentials and SSH
// keys — and can be installed/started without root.

import (
	"github.com/kardianos/service"
)

// systemdUserUnit replaces kardianos/service's built-in unit, which is always
// WantedBy=multi-user.target. That target only exists in the system manager: a
// user unit enabled under it reports "enabled" but never starts at login (or at
// boot, with lingering on). User units belong under default.target.
//
// Ignored on macOS, where launchd is used.
const systemdUserUnit = `[Unit]
Description={{.Description}}
ConditionFileIsExecutable={{.Path|cmdEscape}}
StartLimitIntervalSec=5
StartLimitBurst=10

[Service]
ExecStart={{.Path|cmdEscape}}{{range .Arguments}} {{.|cmd}}{{end}}
Restart=always
RestartSec=120
EnvironmentFile=-/etc/sysconfig/{{.Name}}

[Install]
WantedBy=default.target
`

func userSvc(configPath string) (service.Service, error) {
	if configPath == "" {
		configPath = defaultConfigPath()
	}
	cfg := serviceConfig(configPath)
	if cfg.Option == nil {
		cfg.Option = service.KeyValue{}
	}
	cfg.Option["UserService"] = true
	cfg.Option["SystemdScript"] = systemdUserUnit
	prg := &program{configPath: configPath}
	return service.New(prg, cfg)
}

func installTask(configPath string) error {
	svc, err := userSvc(configPath)
	if err != nil {
		return err
	}
	return svc.Install()
}

func uninstallTask() error {
	svc, err := userSvc("")
	if err != nil {
		return err
	}
	_ = svc.Stop()
	return svc.Uninstall()
}

func startTask() error {
	svc, err := userSvc("")
	if err != nil {
		return err
	}
	return svc.Start()
}

func stopTask() error {
	svc, err := userSvc("")
	if err != nil {
		return err
	}
	return svc.Stop()
}

func statusTask() (string, error) {
	svc, err := userSvc("")
	if err != nil {
		return "unknown", err
	}
	st, err := svc.Status()
	if err != nil {
		return "unknown", err
	}
	switch st {
	case service.StatusRunning:
		return "running", nil
	case service.StatusStopped:
		return "stopped", nil
	default:
		return "unknown", nil
	}
}
