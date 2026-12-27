package audio

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"sync"
)

// Format identifies explicit wire/storage audio encodings so compressed data
// (MP3, Opus) is never confused with raw PCM.
type Format string

const (
	FormatPCMS16LE Format = "pcm_s16le"
	FormatPCMF32LE Format = "pcm_f32le"
	FormatWAV      Format = "wav"
	FormatMP3      Format = "mp3"
	FormatOpus     Format = "opus"
)

func ParseFormat(raw string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pcm", "pcm_s16le", "s16le", "raw":
		return FormatPCMS16LE, nil
	case "pcm_f32le", "f32le", "float32":
		return FormatPCMF32LE, nil
	case "wav":
		return FormatWAV, nil
	case "mp3":
		return FormatMP3, nil
	case "opus":
		return FormatOpus, nil
	default:
		return "", fmt.Errorf("unsupported audio format: %q", raw)
	}
}

func ContentType(f Format) string {
	switch f {
	case FormatMP3:
		return "audio/mpeg"
	case FormatWAV:
		return "audio/wav"
	case FormatOpus:
		return "audio/ogg; codecs=opus"
	case FormatPCMS16LE:
		return "audio/pcm; format=s16le"
	case FormatPCMF32LE:
		return "audio/pcm; format=f32le"
	default:
		return "application/octet-stream"
	}
}

func ValidSampleRate(sr int) bool {
	switch sr {
	case 8000, 12000, 16000, 24000, 48000:
		return true
	default:
		return false
	}
}

// S16LEBytesToFloat32 decodes little-endian signed 16-bit PCM into [-1, 1] float32.
func S16LEBytesToFloat32(b []byte) []float32 {
	n := len(b) / 2
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		s := int16(binary.LittleEndian.Uint16(b[i*2:]))
		out[i] = float32(s) / 32768.0
	}
	return out
}

// S16LEBytesToInt16 decodes little-endian signed 16-bit PCM into []int16.
func S16LEBytesToInt16(b []byte) []int16 {
	n := len(b) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(binary.LittleEndian.Uint16(b[i*2:]))
	}
	return out
}

// F32LEBytesToFloat32 decodes little-endian 32-bit float PCM.
func F32LEBytesToFloat32(b []byte) []float32 {
	n := len(b) / 4
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		bits := binary.LittleEndian.Uint32(b[i*4:])
		v := math.Float32frombits(bits)
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		out[i] = v
	}
	return out
}

// Float32ToS16LEBytes encodes [-1, 1] float32 samples into little-endian S16LE PCM.
func Float32ToS16LEBytes(samples []float32) []byte {
	out := make([]byte, len(samples)*2)
	for i, v := range samples {
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		s := int16(math.Round(float64(v * 32767.0)))
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

// Int16ToS16LEBytes encodes []int16 into little-endian S16LE bytes.
func Int16ToS16LEBytes(samples []int16) []byte {
	out := make([]byte, len(samples)*2)
	for i, s := range samples {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

// DownmixToMono averages interleaved multi-channel float32 samples to mono.
func DownmixToMono(samples []float32, channels int) []float32 {
	if channels <= 1 || len(samples) == 0 {
		return samples
	}
	frames := len(samples) / channels
	out := make([]float32, frames)
	inv := float32(1.0) / float32(channels)
	for i := 0; i < frames; i++ {
		var sum float32
		base := i * channels
		for ch := 0; ch < channels; ch++ {
			sum += samples[base+ch]
		}
		out[i] = sum * inv
	}
	return out
}

// MonoToStereo duplicates mono samples to interleaved stereo.
func MonoToStereo(samples []float32) []float32 {
	out := make([]float32, len(samples)*2)
	for i, s := range samples {
		out[i*2] = s
		out[i*2+1] = s
	}
	return out
}

// ResampleLinear resamples mono float32 audio from srcRate to dstRate using
// linear interpolation. Low CPU overhead for real-time speech on 2 vCPU.
func ResampleLinear(samples []float32, srcRate, dstRate int) []float32 {
	if srcRate == dstRate || len(samples) == 0 {
		return samples
	}
	ratio := float64(srcRate) / float64(dstRate)
	outLen := int(math.Round(float64(len(samples)) / ratio))
	if outLen <= 0 {
		return nil
	}
	out := make([]float32, outLen)
	maxIdx := len(samples) - 1
	for i := 0; i < outLen; i++ {
		pos := float64(i) * ratio
		idx := int(pos)
		if idx >= maxIdx {
			out[i] = samples[maxIdx]
			continue
		}
		frac := float32(pos - float64(idx))
		out[i] = samples[idx]*(1-frac) + samples[idx+1]*frac
	}
	return out
}

// NormalizeTo16kMono converts incoming raw PCM bytes to 16 kHz mono float32.
func NormalizeTo16kMono(raw []byte, format Format, sampleRate, channels int) ([]float32, error) {
	if channels < 1 || channels > 2 {
		return nil, fmt.Errorf("unsupported channel count: %d", channels)
	}
	var samples []float32
	switch format {
	case FormatPCMS16LE:
		samples = S16LEBytesToFloat32(raw)
	case FormatPCMF32LE:
		samples = F32LEBytesToFloat32(raw)
	default:
		return nil, fmt.Errorf("NormalizeTo16kMono requires pcm_s16le or pcm_f32le, got %s", format)
	}
	if channels > 1 {
		samples = DownmixToMono(samples, channels)
	}
	if sampleRate != 16000 {
		samples = ResampleLinear(samples, sampleRate, 16000)
	}
	return samples, nil
}

// BuildWAVHeader creates a 44-byte RIFF/WAVE header for PCM S16LE.
// If dataBytes == 0, writes 0xFFFFFFFF for streaming responses.
func BuildWAVHeader(sampleRate, channels int, dataBytes uint32) []byte {
	hdr := make([]byte, 44)
	const bitsPerSample = 16
	byteRate := uint32(sampleRate * channels * (bitsPerSample / 8))
	blockAlign := uint16(channels * (bitsPerSample / 8))

	riffSize := uint32(0xFFFFFFFF)
	dataSize := uint32(0xFFFFFFFF)
	if dataBytes > 0 {
		dataSize = dataBytes
		riffSize = 36 + dataBytes
	}

	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], riffSize)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(hdr[20:22], 1)  // PCM format = 1
	binary.LittleEndian.PutUint16(hdr[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(hdr[28:32], byteRate)
	binary.LittleEndian.PutUint16(hdr[32:34], blockAlign)
	binary.LittleEndian.PutUint16(hdr[34:36], bitsPerSample)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], dataSize)
	return hdr
}

// RMS computes root-mean-square energy of float32 samples.
func RMS(samples []float32) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	return math.Sqrt(sum / float64(len(samples)))
}

// RingBuffer is a bounded, thread-safe circular buffer for float32 audio samples.
type RingBuffer struct {
	mu    sync.Mutex
	buf   []float32
	cap   int
	head  int
	count int
}

func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = 16000 * 15
	}
	return &RingBuffer{
		buf: make([]float32, capacity),
		cap: capacity,
	}
}

func (r *RingBuffer) Write(samples []float32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range samples {
		if r.count == r.cap {
			// Overwrite oldest sample to keep bounded memory.
			r.buf[r.head] = s
			r.head = (r.head + 1) % r.cap
		} else {
			idx := (r.head + r.count) % r.cap
			r.buf[idx] = s
			r.count++
		}
	}
}

func (r *RingBuffer) Read(n int) []float32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n > r.count {
		n = r.count
	}
	if n == 0 {
		return nil
	}
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		out[i] = r.buf[(r.head+i)%r.cap]
	}
	r.head = (r.head + n) % r.cap
	r.count -= n
	return out
}

func (r *RingBuffer) ReadAll() []float32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 {
		return nil
	}
	out := make([]float32, r.count)
	for i := 0; i < r.count; i++ {
		out[i] = r.buf[(r.head+i)%r.cap]
	}
	r.head = 0
	r.count = 0
	return out
}

func (r *RingBuffer) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func (r *RingBuffer) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.head = 0
	r.count = 0
}
