// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseUnitNames(t *testing.T) {
	files := "nginx.service enabled enabled\ngetty@.service enabled enabled\nsshd.socket enabled enabled\n\n"
	units := "postgresql@15-main.service loaded active running PostgreSQL Cluster 15-main\n● bad.service loaded failed failed Bad\n"
	assert.Equal(t, []string{"nginx.service"}, parseUnitNames(files))
	assert.Equal(t, []string{"postgresql@15-main.service", "bad.service"}, parseUnitNames(units))
}

func TestParseShow(t *testing.T) {
	out := "Id=nginx.service\nDescription=A high performance web server\nLoadState=loaded\nActiveState=active\nSubState=running\n" +
		"UnitFileState=enabled\nExecStart={ path=/usr/sbin/nginx ; argv[]=/usr/sbin/nginx -g daemon on; master_process on; ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\n" +
		"ExecStart={ path=/usr/bin/second ; argv[]=/usr/bin/second ; }\nMainPID=812\nTransient=no\n\n" +
		"Id=run-u7.service\nLoadState=loaded\nMainPID=0\nTransient=yes\n"
	units := parseShow(out)
	require.Len(t, units, 2)
	assert.Equal(t, unitInfo{ID: "nginx.service", Description: "A high performance web server", LoadState: "loaded",
		ActiveState: "active", SubState: "running", UnitFileState: "enabled", ExecPath: "/usr/sbin/nginx", MainPID: 812}, units[0])
	assert.True(t, units[1].Transient)
	assert.Equal(t, "", execStartPath(""))

	quoted := parseShow("Id=x.service\nDescription=\"Regenerate a key-pair once\"\n\nId=y.service\nDescription=Say \"hi\"\n")
	assert.Equal(t, "Regenerate a key-pair once", quoted[0].Description, "quotes around the whole value go")
	assert.Equal(t, `Say "hi"`, quoted[1].Description, "quotes inside it stay")
}

func TestCgroupUnit(t *testing.T) {
	assert.Equal(t, "nginx.service", cgroupUnit("0::/system.slice/nginx.service\n"))
	assert.Equal(t, "nginx.service", cgroupUnit("0::/lxc/101/system.slice/nginx.service\n"))
	assert.Equal(t, "app.service", cgroupUnit("12:pids:/x\n1:name=systemd:/system.slice/app.service\n"))
	assert.Equal(t, "", cgroupUnit("0::/user.slice/user-1000.slice/session-3.scope\n"))
}

func TestProgramPathAndComm(t *testing.T) {
	assert.Equal(t, "/usr/lib/postgresql/15/bin/postgres", programPath("/usr/bin/pg_ctlcluster", "/usr/lib/postgresql/15/bin/postgres"))
	assert.Equal(t, "/opt/app/venv/bin/gunicorn", programPath("/opt/app/venv/bin/gunicorn", "/usr/bin/python3.11"))
	assert.Equal(t, "/usr/sbin/nginx", programPath("/usr/sbin/nginx", "/usr/sbin/nginx (deleted)"))
	assert.Equal(t, "/usr/sbin/nginx", programPath("/usr/sbin/nginx", ""))
	assert.Equal(t, "prometheus-node", commName("/usr/bin/prometheus-node-exporter"))
}

func TestOSService(t *testing.T) {
	assert.True(t, osService("/usr/lib/systemd/systemd-journald", "", ""))
	assert.True(t, osService("/usr/sbin/sshd", "openssh-server", "optional"))
	assert.True(t, osService("/usr/sbin/cron", "cron", "important"))
	assert.True(t, osService("/usr/sbin/NetworkManager", "NetworkManager", ""))
	assert.False(t, osService("/usr/sbin/nginx", "nginx", "optional"))
	assert.False(t, osService("/opt/app/bin/app", "", ""), "a program no package owns is an application")
}

func TestUnitStateAndStart(t *testing.T) {
	assert.Equal(t, "running", unitState("active", "running", false))
	assert.Equal(t, "exited", unitState("active", "exited", false))
	assert.Equal(t, "stopped", unitState("inactive", "dead", false))
	assert.Equal(t, "failed", unitState("failed", "failed", false))
	assert.Equal(t, "starting", unitState("activating", "start", false))
	// A one-shot's run is not a change of state; a retry after failure is.
	assert.Equal(t, "stopped", unitState("activating", "start", true))
	assert.Equal(t, "starting", unitState("activating", "auto-restart", true))
	assert.Equal(t, "auto", unitStart("enabled"))
	assert.Equal(t, "manual", unitStart("disabled"))
	assert.Equal(t, "static", unitStart("static"))
}

func TestOwnerParsers(t *testing.T) {
	assert.Equal(t, []string{"/usr/sbin/sshd", "/sbin/sshd"}, usrMergeAliases("/usr/sbin/sshd"))
	assert.Equal(t, []string{"/bin/true", "/usr/bin/true"}, usrMergeAliases("/bin/true"))
	assert.Equal(t, map[string]string{"/usr/sbin/nginx": "nginx", "/usr/bin/x": "a"},
		parseDpkgSearch("diversion by foo from: /usr/bin/y\nnginx:amd64: /usr/sbin/nginx\na, b: /usr/bin/x\n"))
	got, ok := parseRPMOwners("nginx\nfile /opt/x is not owned by any package\n", []string{"/usr/sbin/nginx", "/opt/x"})
	require.True(t, ok)
	assert.Equal(t, map[string]string{"/usr/sbin/nginx": "nginx"}, got)
	_, ok = parseRPMOwners("a\nb\n", []string{"/one"})
	assert.False(t, ok)
	assert.Equal(t, map[string]string{"cron": "important"}, parsePriorities("cron\timportant\n"))
}

func TestFilterServices(t *testing.T) {
	svcs := []hostService{{Name: "cron.service", builtin: true}, {Name: "nginx.service"}, {Name: "myapp.service"}}
	names := func(s []hostService) (out []string) {
		for _, x := range s {
			out = append(out, x.Name)
		}
		return out
	}
	assert.Equal(t, []string{"nginx.service", "myapp.service"}, names(filterServices(svcs, nil, nil)))
	assert.Equal(t, []string{"cron.service", "nginx.service"}, names(filterServices(svcs, []string{"cron"}, []string{"my*"})))
	assert.Equal(t, []hostService{}, filterServices(svcs[:1], nil, nil), "all filtered: an empty list, not none")
	assert.Nil(t, filterServices(nil, nil, nil))
}

// TestGatherLinuxServices reads a Debian host's systemd units from a fake
// tree and commands: the applications stay, the OS's own are marked.
func TestGatherLinuxServices(t *testing.T) {
	root := fakeRoot(t, map[string]string{
		"proc/sys/kernel/hostname": "app02.example.local\n",
		"var/lib/dpkg/status":      "",
		"run/systemd/system/.keep": "",
		"proc/812/comm":            "nginx\n",
		"proc/813/cgroup":          "0::/system.slice/nginx.service\n",
		"proc/900/comm":            "postgres\n",
		"proc/900/cgroup":          "0::/system.slice/system-postgresql.slice/postgresql@15-main.service\n",
		"proc/net/tcp": procNet(procLine("0.0.0.0:80", "0.0.0.0:0", stateListen, "200") +
			procLine("127.0.0.1:5432", "0.0.0.0:0", stateListen, "201")),
		"opt/myapp/bin/myapp": "",
		"usr/bin/udevadm":     "",
	})
	show := strings.Join([]string{
		"Id=cron.service\nDescription=Regular background program processing daemon\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=enabled\nExecStart={ path=/usr/sbin/cron ; argv[]=/usr/sbin/cron -f ; }\nMainPID=500\nTransient=no",
		"Id=masked.service\nLoadState=masked\nTransient=no",
		"Id=myapp.service\nDescription=My app\nLoadState=loaded\nActiveState=inactive\nSubState=dead\nUnitFileState=disabled\nExecStart={ path=/opt/myapp/bin/myapp ; argv[]=/opt/myapp/bin/myapp ; }\nMainPID=0\nTransient=no",
		"Id=nginx.service\nDescription=A high performance web server and a reverse proxy server\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=enabled\nExecStart={ path=/usr/sbin/nginx ; argv[]=/usr/sbin/nginx ; }\nMainPID=812\nTransient=no",
		"Id=postgresql@15-main.service\nDescription=PostgreSQL Cluster 15-main\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=enabled-runtime\nExecStart={ path=/usr/bin/pg_ctlcluster ; argv[]=/usr/bin/pg_ctlcluster --skip-systemctl-redirect 15-main start ; }\nMainPID=900\nTransient=no",
		"Id=systemd-udev-trigger.service\nDescription=Coldplug All udev Devices\nLoadState=loaded\nActiveState=active\nSubState=exited\nUnitFileState=static\nExecStart={ path=udevadm ; argv[]=udevadm trigger --type=all --action=add ; }\nMainPID=0\nTransient=no",
		"Id=systemd-journald.service\nDescription=Journal Service\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=static\nExecStart={ path=/lib/systemd/systemd-journald ; argv[]=/lib/systemd/systemd-journald ; }\nMainPID=300\nTransient=no",
	}, "\n\n") + "\n"
	var dpkgSearched []string
	run := func(_ context.Context, name string, args ...string) (string, error) {
		switch {
		case name == "systemctl" && args[0] == "list-unit-files":
			return "cron.service enabled enabled\nmasked.service masked enabled\nmyapp.service disabled enabled\nnginx.service enabled enabled\n" +
				"postgresql@.service indirect enabled\nsystemd-journald.service static -\n", nil
		case name == "systemctl" && args[0] == "list-units":
			return "postgresql@15-main.service loaded active running PostgreSQL Cluster 15-main\nrun-u7.service loaded active running /bin/true\n", nil
		case name == "systemctl" && args[0] == "show":
			return show, nil
		case name == "dpkg-query" && args[0] == "-S":
			dpkgSearched = args[1:]
			return "cron: /usr/sbin/cron\nnginx: /usr/sbin/nginx\nudev: /usr/bin/udevadm\npostgresql-15: /usr/lib/postgresql/15/bin/postgres\n", os.ErrInvalid
		case name == "dpkg-query" && args[0] == "-W" && strings.Contains(args[2], "Priority"):
			return "cron\timportant\nnginx\toptional\nudev\timportant\npostgresql-15\toptional\n", nil
		case name == "dpkg-query":
			return "cron\t3.0pl1-162\tamd64\tii\nnginx\t1.22.1-9\tamd64\tii\npostgresql-15\t15.5-0+deb12u1\tamd64\tii\n", nil
		case name == "hostname":
			return "app02.example.local\n", nil
		}
		return "", errNotFound
	}
	h := linuxHost{Root: root, Run: run,
		SocketOwners: func() map[string]sockOwner {
			return map[string]sockOwner{"200": {Name: "nginx", PID: 813}, "201": {Name: "postgres", PID: 900}}
		},
		ReadLink: func(p string) (string, error) {
			switch filepath.ToSlash(p) {
			case filepath.ToSlash(filepath.Join(root, "proc", "812", "exe")):
				return "/usr/sbin/nginx", nil
			case filepath.ToSlash(filepath.Join(root, "proc", "900", "exe")):
				return "/usr/lib/postgresql/15/bin/postgres", nil
			}
			return "", os.ErrNotExist
		},
	}
	f, err := h.gather(context.Background())
	require.NoError(t, err)
	assert.NotContains(t, f.Unreadable, "services")
	assert.NotContains(t, dpkgSearched, "/lib/systemd/systemd-journald", "systemd's own helpers need no lookup")
	assert.Contains(t, dpkgSearched, "/usr/bin/udevadm", "a bare ExecStart program is found in systemd's search path")

	sent := filterServices(f.Services, nil, nil)
	b, err := json.Marshal(sent)
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"name":"nginx.service","display_name":"A high performance web server and a reverse proxy server","process":"nginx",
		 "listen_ports":[80],"version":"1.22.1-9","package":"nginx","state":"running","start":"auto"},
		{"name":"myapp.service","display_name":"My app","process":"myapp","state":"stopped","start":"manual"},
		{"name":"postgresql@15-main.service","display_name":"PostgreSQL Cluster 15-main","process":"postgres",
		 "listen_ports":[5432],"version":"15.5-0+deb12u1","package":"postgresql-15","state":"running","start":"auto"}
	]`, string(b))
	require.Len(t, f.Services, 6, "cron, udev-trigger and journald are gathered, marked as the OS's")

	item := buildItem(hostFacts{Hostname: "app02", Services: filterServices(f.Services, []string{"cron"}, nil)}, "")
	assert.Contains(t, string(item.Observed["services"]), `"cron.service"`)
}

func TestLinuxServicesWithoutSystemd(t *testing.T) {
	h := linuxHost{Root: fakeRoot(t, map[string]string{}), Run: fakeRun(nil)}
	svcs, err := h.services(context.Background(), nil, nil)
	require.NoError(t, err)
	assert.Nil(t, svcs, "not booted with systemd: no services, and nothing kept")

	h = linuxHost{Root: fakeRoot(t, map[string]string{"run/systemd/system/.keep": ""}), Run: fakeRun(nil)}
	_, err = h.services(context.Background(), nil, nil)
	assert.Error(t, err, "systemctl missing on a systemd host: unreadable, so the last list is kept")
}
