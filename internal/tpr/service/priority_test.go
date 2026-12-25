package service

import (
	"slices"
	"testing"
)

func TestInOwnUnit(t *testing.T) {
	for cgroup, want := range map[string]bool{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/token-proxy-router.service\n": true,
		"12:cpu:/x\n0::/user.slice/user@1000.service/app.slice/token-proxy-router.service\n":      true,
		"0::/user.slice/user@1000.service/app.slice/some-terminal.scope\n":                        false,
		"0::/user.slice/user@1000.service/app.slice/token-proxy-router.service.d/x.scope\n":       false,
		"0::/user.slice/user@1000.service/app.slice/other-token-proxy-router.service\n":           false,
		"12:cpu:/user.slice/token-proxy-router.service\n":                                         false,
		"0::/\n": false,
		"":       false,
	} {
		if got := inOwnUnit(cgroup); got != want {
			t.Errorf("%q: got %v", cgroup, got)
		}
	}
}

func TestRaiseWeight(t *testing.T) {
	const show, set = "systemctl --user show", "systemctl --user set-property --runtime token-proxy-router.service CPUWeight=1000"
	for name, tc := range map[string]struct {
		weight string
		fail   map[string]string
		want   bool
		sets   bool
		err    bool
	}{
		"an older unit":           {weight: "[not set]\n", want: true, sets: true},
		"a current unit":          {weight: "1000\n"},
		"a weight the user set":   {weight: "50\n"},
		"systemd cannot be asked": {fail: map[string]string{show: "no bus"}, err: true},
		"systemd refuses":         {weight: "[not set]\n", fail: map[string]string{"systemctl --user set-property": "denied"}, sets: true, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeRun{out: map[string]string{show: tc.weight}, fail: tc.fail}
			m, _, _ := testManager(t, "linux", fake)
			got, err := m.raiseWeight()
			if got != tc.want || (err != nil) != tc.err {
				t.Fatalf("got %v, %v", got, err)
			}
			if slices.Contains(fake.calls, set) != tc.sets {
				t.Fatalf("calls: %q", fake.calls)
			}
		})
	}
}
