//go:build !cgo

package opus

import "fmt"

type Config struct {
	SampleRate      int
	Channels        int
	Bitrate         int
	FrameDurationMS int
	Application     string
}

func DefaultConfig() Config {
	return Config{
		SampleRate:      24000,
		Channels:        1,
		Bitrate:         30000,
		FrameDurationMS: 20,
		Application:     "voip",
	}
}

func (c Config) FrameSize() int {
	return c.SampleRate * c.FrameDurationMS / 1000
}

type Encoder struct{}

func NewEncoder(cfg Config) (*Encoder, error) {
	return nil, fmt.Errorf("opus encoding requires CGO and libopus-dev")
}

func (e *Encoder) SetBitrate(int) error          { return fmt.Errorf("opus unavailable") }
func (e *Encoder) FrameSize() int                { return 0 }
func (e *Encoder) Config() Config                { return DefaultConfig() }
func (e *Encoder) EncodePCM([]int16) ([][]byte, error) { return nil, fmt.Errorf("opus unavailable") }
func (e *Encoder) Flush() ([][]byte, error)      { return nil, fmt.Errorf("opus unavailable") }
func (e *Encoder) Close()                        {}

type Decoder struct{}

func NewDecoder(int, int) (*Decoder, error) {
	return nil, fmt.Errorf("opus decoding requires CGO and libopus-dev")
}

func (d *Decoder) Decode([]byte) ([]int16, error) { return nil, fmt.Errorf("opus unavailable") }
func (d *Decoder) Close()                         {}
