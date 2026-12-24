package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/config"
)

const hostMemoryTTL = 7 * 24 * time.Hour

type HostRecord struct {
	MachineID  int64     `json:"machine_id"`
	HostID     int64     `json:"host_id"`
	MBps       float64   `json:"mbps"`
	MeasuredAt time.Time `json:"measured_at"`
}

type hostFile struct {
	Hosts []HostRecord `json:"hosts"`
}

func hostsPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hosts.json"), nil
}

func LoadHosts() ([]HostRecord, error) {
	path, err := hostsPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var f hostFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	now := time.Now()
	out := f.Hosts[:0]
	for _, h := range f.Hosts {
		if now.Sub(h.MeasuredAt) <= hostMemoryTTL {
			out = append(out, h)
		}
	}
	return out, nil
}

func SaveHostMeasure(machineID, hostID int64, mbps float64) error {
	if _, err := config.EnsureDir(); err != nil {
		return err
	}
	hosts, err := LoadHosts()
	if err != nil {
		return err
	}
	found := false
	for i, h := range hosts {
		if (machineID != 0 && h.MachineID == machineID) || (hostID != 0 && h.HostID == hostID) {
			hosts[i] = HostRecord{MachineID: machineID, HostID: hostID, MBps: mbps, MeasuredAt: time.Now()}
			found = true
			break
		}
	}
	if !found {
		hosts = append(hosts, HostRecord{MachineID: machineID, HostID: hostID, MBps: mbps, MeasuredAt: time.Now()})
	}
	path, err := hostsPath()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(hostFile{Hosts: hosts}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func ClearHosts() error {
	path, err := hostsPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func SlowHostIDs(minMBps float64) (machines, hosts map[int64]bool, measured map[int64]float64) {
	machines = map[int64]bool{}
	hosts = map[int64]bool{}
	measured = map[int64]float64{}
	recs, err := LoadHosts()
	if err != nil {
		return machines, hosts, measured
	}
	for _, h := range recs {
		if h.MachineID != 0 {
			measured[h.MachineID] = h.MBps
		}
		if h.HostID != 0 {
			measured[h.HostID] = h.MBps
		}
		if minMBps > 0 && h.MBps > 0 && h.MBps < minMBps {
			if h.MachineID != 0 {
				machines[h.MachineID] = true
			}
			if h.HostID != 0 {
				hosts[h.HostID] = true
			}
		}
	}
	return machines, hosts, measured
}

func pidPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "up.pid"), nil
}

func WritePID() error {
	if _, err := config.EnsureDir(); err != nil {
		return err
	}
	path, err := pidPath()
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
}

func ClearPID() error {
	path, err := pidPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func SignalUp() error {
	path, err := pidPath()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 || pid == os.Getpid() {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	_ = proc.Signal(os.Interrupt)
	return nil
}
