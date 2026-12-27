package audio

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
)

// TranscodeToPCM16kMono uses FFmpeg over stdin/stdout (no temp files) to decode
// any supported uploaded audio container (WAV, MP3, OGG, WebM, FLAC, M4A) into
// 16 kHz mono signed 16-bit little-endian PCM bytes.
func TranscodeToPCM16kMono(ctx context.Context, ffmpegBin string, src io.Reader) ([]byte, error) {
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, ffmpegBin,
		"-hide_banner",
		"-loglevel", "error",
		"-i", "pipe:0",
		"-vn",
		"-ac", "1",
		"-ar", "16000",
		"-f", "s16le",
		"pipe:1",
	)
	cmd.Stdin = src
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg decode failed: %w: %s", err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// StreamingDecoder wraps a persistent FFmpeg pipe decoding compressed MP3 audio
// chunks into raw PCM S16LE on the fly without writing files to disk.
type StreamingDecoder struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr bytes.Buffer
}

// NewStreamingMP3ToPCMDecoder starts FFmpeg reading MP3 from stdin and writing
// PCM S16LE at sampleRate/channels to stdout immediately.
func NewStreamingMP3ToPCMDecoder(ctx context.Context, ffmpegBin string, sampleRate, channels int) (*StreamingDecoder, error) {
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, ffmpegBin,
		"-hide_banner",
		"-loglevel", "error",
		"-fflags", "+nobuffer",
		"-flags", "low_delay",
		"-probesize", "32",
		"-analyzeduration", "0",
		"-f", "mp3",
		"-i", "pipe:0",
		"-ac", strconv.Itoa(channels),
		"-ar", strconv.Itoa(sampleRate),
		"-f", "s16le",
		"-flush_packets", "1",
		"pipe:1",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("ffmpeg stdout pipe: %w", err)
	}
	d := &StreamingDecoder{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
	}
	cmd.Stderr = &d.stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start ffmpeg mp3 decoder: %w", err)
	}
	return d, nil
}

func (d *StreamingDecoder) Write(p []byte) (int, error) {
	return d.stdin.Write(p)
}

func (d *StreamingDecoder) CloseInput() error {
	return d.stdin.Close()
}

func (d *StreamingDecoder) Read(p []byte) (int, error) {
	return d.stdout.Read(p)
}

func (d *StreamingDecoder) Wait() error {
	err := d.cmd.Wait()
	if err != nil {
		return fmt.Errorf("ffmpeg wait: %w: %s", err, d.stderr.String())
	}
	return nil
}

func (d *StreamingDecoder) Close() error {
	_ = d.stdin.Close()
	_ = d.stdout.Close()
	if d.cmd.Process != nil {
		_ = d.cmd.Process.Kill()
	}
	_ = d.cmd.Wait()
	return nil
}
