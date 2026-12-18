package proto

import (
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"math"
)

const maxFrameDim = 16384

// Frame is a decoded offscreen video frame from the helper's frame channel.
type Frame struct {
	SizeGen uint32
	NavGen  uint32
	Width   int
	Height  int
	Scale   float32
	Image   *image.RGBA
}

// WriteFrame writes a v1 BGRA frame (header + raw pixels) to w.
func WriteFrame(w io.Writer, sizeGen, navGen, width, height uint32, scale float32, bgra []byte) error {
	want := int64(width) * int64(height) * 4
	if int64(len(bgra)) != want {
		return fmt.Errorf("frame pixel length %d != %dx%dx4 (%d)", len(bgra), width, height, want)
	}
	var hdr [FrameHeaderBytes]byte
	binary.LittleEndian.PutUint32(hdr[0:4], FrameMagic)
	binary.LittleEndian.PutUint32(hdr[4:8], sizeGen)
	binary.LittleEndian.PutUint32(hdr[8:12], navGen)
	binary.LittleEndian.PutUint32(hdr[12:16], width)
	binary.LittleEndian.PutUint32(hdr[16:20], height)
	binary.LittleEndian.PutUint32(hdr[20:24], math.Float32bits(scale))
	binary.LittleEndian.PutUint32(hdr[24:28], PixelFormatBGRA8888)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(bgra)
	return err
}

// ReadFrame reads one v1 frame from r and converts BGRA8888 to RGBA.
func ReadFrame(r io.Reader) (*Frame, error) {
	var hdr [FrameHeaderBytes]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	magic := binary.LittleEndian.Uint32(hdr[0:4])
	if magic != FrameMagic {
		return nil, fmt.Errorf("invalid frame magic 0x%08x (want 0x%08x)", magic, FrameMagic)
	}
	sizeGen := binary.LittleEndian.Uint32(hdr[4:8])
	navGen := binary.LittleEndian.Uint32(hdr[8:12])
	w := binary.LittleEndian.Uint32(hdr[12:16])
	h := binary.LittleEndian.Uint32(hdr[16:20])
	scale := math.Float32frombits(binary.LittleEndian.Uint32(hdr[20:24]))
	format := binary.LittleEndian.Uint32(hdr[24:28])
	if format != PixelFormatBGRA8888 {
		return nil, fmt.Errorf("unsupported frame pixel format %d", format)
	}
	if w == 0 || h == 0 || w > maxFrameDim || h > maxFrameDim {
		return nil, fmt.Errorf("invalid frame dimensions %dx%d", w, h)
	}
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	if _, err := io.ReadFull(r, img.Pix); err != nil {
		return nil, err
	}
	// Swizzle BGRA -> RGBA in place.
	pix := img.Pix
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2] = pix[i+2], pix[i]
	}
	return &Frame{
		SizeGen: sizeGen,
		NavGen:  navGen,
		Width:   int(w),
		Height:  int(h),
		Scale:   scale,
		Image:   img,
	}, nil
}
