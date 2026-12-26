package node //nolint:testpackage // the address policy and the picture limits have no exported form

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"net"
	"net/netip"
	"testing"

	"github.com/nanostack-dev/saltimbanque"
	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
)

func TestBrowserHostCheckAddress(t *testing.T) {
	for _, tc := range []struct {
		address         string
		private, public bool // allowed under each policy
	}{
		{"1.1.1.1", true, true},
		{"2606:4700:4700::1111", true, true},
		{"10.0.0.5", true, false},
		{"192.168.1.10", true, false},
		{"127.0.0.1", true, false},
		{"::1", true, false},
		{"100.101.102.103", true, false}, // a tailnet address
		{"fd00::1", true, false},
		{"::ffff:10.0.0.5", true, false},
		{"64:ff9b::a00:5", true, false}, // 10.0.0.5 through NAT64
		{"64:ff9b::101:101", true, true},
		{"169.254.169.254", false, false},
		{"::ffff:169.254.169.254", false, false},
		{"64:ff9b::a9fe:a9fe", false, false}, // 169.254.169.254 through NAT64
		{"fd00:ec2::254", false, false},
		{"100.100.100.200", false, false},
		{"fe80::1", false, false},
		{"224.0.0.1", false, false},
		{"0.0.0.0", false, false},
		{"::", false, false},
	} {
		for network, allowed := range map[string]bool{
			BrowserNetworkPrivate: tc.private, BrowserNetworkPublic: tc.public,
		} {
			t.Run(network+" "+tc.address, func(t *testing.T) {
				host := &BrowserHost{options: BrowserOptions{Network: network}}
				err := host.checkAddress(netip.MustParseAddr(tc.address))
				if allowed {
					require.NoError(t, err)
					return
				}
				require.ErrorIs(t, err, saltimbanque.ErrBlocked)
			})
		}
	}
}

// addressConn is a connection that reached the given address.
type addressConn struct {
	net.Conn

	to     string
	closed bool
}

func (c *addressConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.to))
}

func (c *addressConn) Close() error { c.closed = true; return nil }

// A tailnet resolves names itself: the policy holds for the address it reached.
func TestBrowserHostChecksWhereTheTailnetLed(t *testing.T) {
	var conn *addressConn
	netdial.Set(func(context.Context, string, string) (net.Conn, error) { return conn, nil })
	defer netdial.Set(nil)
	host := &BrowserHost{options: BrowserOptions{Network: BrowserNetworkPrivate}}

	conn = &addressConn{to: "100.101.102.103:80"}
	_, err := host.dial(t.Context(), "tcp", "app.example:80")
	require.NoError(t, err)

	conn = &addressConn{to: "169.254.169.254:80"}
	_, err = host.dial(t.Context(), "tcp", "innocent.example:80")
	require.ErrorIs(t, err, saltimbanque.ErrBlocked)
	assert.True(t, conn.closed)

	conn = &addressConn{to: "100.101.102.103:80"}
	_, err = host.dial(t.Context(), "tcp", "169.254.169.254:80")
	require.ErrorIs(t, err, saltimbanque.ErrBlocked, "refused before the dial")
}

func TestNewBrowserHostRefusesAnUnknownNetwork(t *testing.T) {
	_, err := NewBrowserHost(t.Context(), BrowserOptions{Network: "everything"})
	require.ErrorContains(t, err, "neither private nor public")
}

func picture(t *testing.T, width, height int, noise bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	random := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = 0xff
		if noise {
			img.Pix[i] = uint8(random.UintN(256))
		}
	}
	img.Set(0, 0, color.Black)
	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, img))
	return encoded.Bytes()
}

func TestBrowserScreenshots(t *testing.T) {
	t.Run("a page becomes a JPEG with its size", func(t *testing.T) {
		paid := []steps.Picture{{Step: 2, Name: "paid", Bytes: picture(t, 640, 480, false)}}
		shots := browserScreenshots(paid, 0, false)
		require.Len(t, shots, 1)
		assert.Equal(t, 2, shots[0].Step)
		assert.Equal(t, "paid", shots[0].Name)
		assert.Equal(t, 640, shots[0].Width)
		assert.Equal(t, 480, shots[0].Height)
		assert.Empty(t, shots[0].Omitted)
		_, format, err := image.Decode(bytes.NewReader(shots[0].Data))
		require.NoError(t, err)
		assert.Equal(t, "jpeg", format)
	})
	t.Run("a picture over the limit is dropped, never cut", func(t *testing.T) {
		shots := browserScreenshots([]steps.Picture{{Bytes: picture(t, 1600, 1200, true)}}, 0, false)
		assert.Empty(t, shots[0].Data)
		assert.Equal(t, "too_large", shots[0].Omitted)
		assert.Equal(t, 1600, shots[0].Width)
	})
	t.Run("a picture of a phone gets half its size before it is dropped", func(t *testing.T) {
		phone := []steps.Picture{{Bytes: picture(t, 1000, 1000, true)}}
		assert.Equal(t, "too_large", browserScreenshots(phone, 0, false)[0].Omitted)
		shot := browserScreenshots(phone, 0, true)[0]
		assert.Empty(t, shot.Omitted)
		assert.NotEmpty(t, shot.Data)
		assert.LessOrEqual(t, len(shot.Data), maxBrowserScreenshotBytes)
		assert.Equal(t, 500, shot.Width)

		shots := browserScreenshots([]steps.Picture{{Bytes: picture(t, 3000, 3000, true)}}, 0, true)
		assert.Equal(t, "too_large", shots[0].Omitted)
		assert.Empty(t, shots[0].Data)
	})
	t.Run("the last picture has the first claim on the space", func(t *testing.T) {
		var pictures []steps.Picture
		for range maxBrowserScreenshots {
			pictures = append(pictures, steps.Picture{Bytes: picture(t, 620, 620, true)})
		}
		shots := browserScreenshots(pictures, 0, false)
		total := 0
		for _, shot := range shots {
			total += len(shot.Data)
		}
		assert.LessOrEqual(t, total, maxBrowserPicturesBytes)
		assert.NotEmpty(t, shots[len(shots)-1].Data)
		assert.Equal(t, "too_large", shots[0].Omitted)
	})
	t.Run("the picture of a failure becomes smaller until it fits", func(t *testing.T) {
		pictures := []steps.Picture{
			{Name: "paid", Bytes: picture(t, 620, 620, true)}, {Name: "failure", Bytes: picture(t, 2400, 2400, true)},
		}
		shot := browserScreenshots(pictures, 0, false)[1]
		assert.Empty(t, shot.Omitted)
		assert.NotEmpty(t, shot.Data)
		assert.LessOrEqual(t, len(shot.Data), maxBrowserPicturesBytes)
		decoded, _, err := image.Decode(bytes.NewReader(shot.Data))
		require.NoError(t, err)
		assert.Equal(t, image.Rect(0, 0, shot.Width, shot.Height), decoded.Bounds())
		assert.Equal(t, shot.Width, shot.Height)
	})
	t.Run("a picture that may show a secret has no data", func(t *testing.T) {
		page := picture(t, 640, 480, false)
		shots := browserScreenshots([]steps.Picture{{Step: 1, Bytes: page}, {Step: 3, Bytes: page}}, 2, false)
		assert.Empty(t, shots[0].Data)
		assert.Equal(t, "may_show_secret", shots[0].Omitted)
		assert.NotEmpty(t, shots[1].Data)
	})
	t.Run("bytes that are no picture", func(t *testing.T) {
		shots := browserScreenshots([]steps.Picture{{Bytes: []byte("no")}}, 0, false)
		assert.Equal(t, "unreadable", shots[0].Omitted)
	})
}
