package pluginmgr

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
)

// ReadWAVPCM16 reads a standard RIFF/WAVE PCM16 file and returns samples and sample rate.
func ReadWAVPCM16(path string) ([]int16, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(b) < 44 {
		return nil, 0, errors.New("wav file too short")
	}
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a RIFF/WAVE file")
	}
	pos := 12
	var sampleRate int
	var bitsPerSample uint16
	var channels uint16
	var data []byte
	for pos+8 <= len(b) {
		chunkID := string(b[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		pos += 8
		if chunkSize < 0 || pos+chunkSize > len(b) {
			return nil, 0, errors.New("corrupt wav chunk size")
		}
		chunk := b[pos : pos+chunkSize]
		switch chunkID {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, 0, errors.New("invalid wav fmt chunk")
			}
			audioFormat := binary.LittleEndian.Uint16(chunk[0:2])
			if audioFormat != 1 {
				return nil, 0, fmt.Errorf("unsupported wav audio format %d (expected PCM=1)", audioFormat)
			}
			channels = binary.LittleEndian.Uint16(chunk[2:4])
			sampleRate = int(binary.LittleEndian.Uint32(chunk[4:8]))
			bitsPerSample = binary.LittleEndian.Uint16(chunk[14:16])
		case "data":
			data = chunk
		}
		pos += chunkSize
		if chunkSize%2 == 1 {
			pos++
		}
	}
	if sampleRate == 0 || bitsPerSample != 16 || channels == 0 || len(data) == 0 {
		return nil, 0, errors.New("wav must contain valid 16-bit PCM fmt and data chunks")
	}
	frameBytes := int(channels) * 2
	numFrames := len(data) / frameBytes
	samples := make([]int16, numFrames)
	for i := 0; i < numFrames; i++ {
		samples[i] = int16(binary.LittleEndian.Uint16(data[i*frameBytes : i*frameBytes+2]))
	}
	return samples, sampleRate, nil
}
