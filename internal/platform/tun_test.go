package platform

import (
	"net"
	"testing"
)

func TestTUNInterfaceActiveByNameOrAddress(t *testing.T) {
	originalInterfaces := listInterfaces
	t.Cleanup(func() { listInterfaces = originalInterfaces })
	listInterfaces = func() ([]net.Interface, error) {
		return []net.Interface{
			{Index: 1, Name: "lo0", Flags: net.FlagUp | net.FlagLoopback, MTU: 1500},
			{Index: 2, Name: "utun-mio", Flags: net.FlagUp, MTU: 1500},
		}, nil
	}
	originalAddrs := listInterfaceAddrs
	t.Cleanup(func() { listInterfaceAddrs = originalAddrs })
	addrsByIndex := map[int][]net.Addr{
		1: {&net.IPNet{IP: net.ParseIP("127.0.0.1")}},
		2: {&net.IPNet{IP: net.ParseIP("172.19.0.1")}},
	}
	listInterfaceAddrs = func(inter *net.Interface) ([]net.Addr, error) {
		return addrsByIndex[inter.Index], nil
	}

	active, err := TUNInterfaceActive("utun-mio", nil)
	if err != nil || !active {
		t.Fatalf("TUNInterfaceActive(by name) = %v,%v want true,nil", active, err)
	}
	active, err = TUNInterfaceActive("missing", nil)
	if err != nil || active {
		t.Fatalf("TUNInterfaceActive(missing name) = %v,%v want false,nil", active, err)
	}
	active, err = TUNInterfaceActive("", []string{"172.19.0.1"})
	if err != nil || !active {
		t.Fatalf("TUNInterfaceActive(by address) = %v,%v want true,nil", active, err)
	}
	active, err = TUNInterfaceActive("", []string{"198.18.0.1"})
	if err != nil || active {
		t.Fatalf("TUNInterfaceActive(absent address) = %v,%v want false,nil", active, err)
	}
	active, err = TUNInterfaceActive("", nil)
	if err != nil || active {
		t.Fatalf("TUNInterfaceActive(no criteria) = %v,%v want false,nil", active, err)
	}
}
