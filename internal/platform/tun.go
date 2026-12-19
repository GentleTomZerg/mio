package platform

import (
	"fmt"
	"net"
)

var (
	listInterfaces     = net.Interfaces
	listInterfaceAddrs = func(inter *net.Interface) ([]net.Addr, error) {
		return inter.Addrs()
	}
)

// TUNInterfaceActive reports whether an interface matching the configured name
// or one of the expected TUN addresses is up.
func TUNInterfaceActive(name string, addresses []string) (bool, error) {
	interfaces, err := listInterfaces()
	if err != nil {
		return false, fmt.Errorf("list network interfaces: %w", err)
	}
	if name != "" {
		for _, inter := range interfaces {
			if inter.Name != name {
				continue
			}
			return inter.Flags&net.FlagUp != 0, nil
		}
		return false, nil
	}
	want := make([]net.IP, 0, len(addresses))
	for _, raw := range addresses {
		ip := net.ParseIP(raw)
		if ip != nil {
			want = append(want, ip)
		}
	}
	if len(want) == 0 {
		return false, nil
	}
	for _, inter := range interfaces {
		if inter.Flags&net.FlagUp == 0 || inter.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := listInterfaceAddrs(&inter)
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch value := addr.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			for _, target := range want {
				if ip != nil && ip.Equal(target) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
