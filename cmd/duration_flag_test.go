package cmd

import (
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDaysDurationSet(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    time.Duration
		wantErr error
	}{
		{name: "a Go duration", in: "90m", want: 90 * time.Minute},
		{name: "hours", in: "2h", want: 2 * time.Hour},
		{name: "days", in: "7d", want: 7 * 24 * time.Hour},
		{name: "a fractional day", in: "1.5d", want: 36 * time.Hour},
		{name: "days with a Go remainder", in: "1d12h", want: 36 * time.Hour},
		{name: "a negative day count", in: "-1d", want: -24 * time.Hour},
		{name: "an unknown unit", in: "7x", wantErr: errInvalidDuration("7x")},
		{name: "days with no number", in: "d", wantErr: errInvalidDuration("d")},
		{name: "a bad remainder after days", in: "1dfoo", wantErr: errInvalidDuration("1dfoo")},
		{name: "a negative day count with a remainder is negative throughout", in: "-1d12h", want: -36 * time.Hour},
		{name: "a signed remainder after days", in: "1d-5m", wantErr: errInvalidDuration("1d-5m")},
		{name: "a remainder that overflows", in: "100000d200000h", wantErr: errInvalidDuration("100000d200000h")},
		{name: "the largest accepted day count", in: "100000d", want: 100000 * 24 * time.Hour},
		{name: "a day count past the limit", in: "100001d", wantErr: errInvalidDuration("100001d")},
		{name: "a day count near the int64 edge is rejected by the day bound", in: "106751.99999999999d", wantErr: errInvalidDuration("106751.99999999999d")},
		{name: "empty", in: "", wantErr: errInvalidDuration("")},
		{name: "infinity", in: "infd", wantErr: errInvalidDuration("infd")},
		{name: "not a number", in: "nand", wantErr: errInvalidDuration("nand")},
		{name: "exponent notation", in: "1e9d", wantErr: errInvalidDuration("1e9d")},
		{name: "a hex float", in: "0x1p4d", wantErr: errInvalidDuration("0x1p4d")},
		{name: "digit separators", in: "1_0d", wantErr: errInvalidDuration("1_0d")},
		{name: "two decimal points", in: "1.2.3d", wantErr: errInvalidDuration("1.2.3d")},
		{name: "a bare decimal point", in: ".d", wantErr: errInvalidDuration(".d")},
		{name: "a leading decimal point, as time.ParseDuration allows", in: ".5d", want: 12 * time.Hour},
		{name: "a trailing decimal point, as time.ParseDuration allows", in: "1.d", want: 24 * time.Hour},
		{name: "a plus sign", in: "+2d", want: 48 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var d daysDuration
			err := d.Set(tc.in)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, time.Duration(d))
		})
	}
}

func TestDaysDurationFlag(t *testing.T) {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	d := daysDuration(15 * time.Minute)
	fs.Var(&d, "since", "")

	assert.Equal(t, "15m0s", fs.Lookup("since").DefValue)
	require.NoError(t, fs.Parse([]string{"--since", "7d"}))

	got, err := fs.GetDuration("since")
	require.NoError(t, err)
	assert.Equal(t, 7*24*time.Hour, got, "GetDuration reads a daysDuration as a duration flag")
}
