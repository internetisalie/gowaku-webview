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
	SizeGen   uint32
	NavGen    uint32
	Width     int
	Height    int
	Scale     float32
	Format    uint32
	PipeBytes int64
	Image     *image.RGBA
}

// WriteFrame writes a v1 full BGRA frame (header + raw pixels) to w.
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

// ReadFrame reads one full BGRA frame (backwards-compatible wrapper around ReadFrameInto).
func ReadFrame(r io.Reader) (*Frame, error) {
	return ReadFrameInto(r, nil, nil)
}

// ReadFrameInto reads one frame (full BGRA, dirty-rect BGRA, or SHM dirty-rect) and returns a fresh *image.RGBA snapshot.
// If prev has matching dimensions, dirty-rect modes composite onto a copy of prev.
func ReadFrameInto(r io.Reader, prev *image.RGBA, shm []byte) (*Frame, error) {
	var hdr [FrameHeaderBytes]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	pipeBytes := int64(FrameHeaderBytes)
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
	if w == 0 || h == 0 || w > maxFrameDim || h > maxFrameDim {
		return nil, fmt.Errorf("invalid frame dimensions %dx%d", w, h)
	}

	switch format {
	case PixelFormatBGRA8888:
		img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
		if _, err := io.ReadFull(r, img.Pix); err != nil {
			return nil, err
		}
		pipeBytes += int64(len(img.Pix))
		swizzleBGRA(img.Pix)
		return &Frame{
			SizeGen:   sizeGen,
			NavGen:    navGen,
			Width:     int(w),
			Height:    int(h),
			Scale:     scale,
			Format:    format,
			PipeBytes: pipeBytes,
			Image:     img,
		}, nil

	case PixelFormatDirtyBGRA8888:
		var rcBuf [4]byte
		if _, err := io.ReadFull(r, rcBuf[:]); err != nil {
			return nil, err
		}
		pipeBytes += 4
		rectCount := binary.LittleEndian.Uint32(rcBuf[:])
		if rectCount > 4096 {
			return nil, fmt.Errorf("dirty rect count too large: %d", rectCount)
		}
		img := cloneOrAllocRGBA(prev, int(w), int(h))
		var rHdr [16]byte
		var scratch []byte
		stride := int(w) * 4
		for i := uint32(0); i < rectCount; i++ {
			if _, err := io.ReadFull(r, rHdr[:]); err != nil {
				return nil, err
			}
			pipeBytes += 16
			rx := int(binary.LittleEndian.Uint32(rHdr[0:4]))
			ry := int(binary.LittleEndian.Uint32(rHdr[4:8]))
			rw := int(binary.LittleEndian.Uint32(rHdr[8:12]))
			rh := int(binary.LittleEndian.Uint32(rHdr[12:16]))
			if rx < 0 || ry < 0 || rw < 0 || rh < 0 || rx+rw > int(w) || ry+rh > int(h) {
				return nil, fmt.Errorf("dirty rect out of bounds: (%d,%d,%d,%d) in %dx%d", rx, ry, rw, rh, w, h)
			}
			need := rw * rh * 4
			if cap(scratch) < need {
				scratch = make([]byte, need)
			}
			buf := scratch[:need]
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil, err
			}
			pipeBytes += int64(need)
			rowBytes := rw * 4
			for row := 0; row < rh; row++ {
				srcRow := buf[row*rowBytes : (row+1)*rowBytes]
				dstOff := (ry+row)*stride + rx*4
				dstRow := img.Pix[dstOff : dstOff+rowBytes]
				copySwizzleBGRA(dstRow, srcRow)
			}
		}
		return &Frame{
			SizeGen:   sizeGen,
			NavGen:    navGen,
			Width:     int(w),
			Height:    int(h),
			Scale:     scale,
			Format:    format,
			PipeBytes: pipeBytes,
			Image:     img,
		}, nil

	case PixelFormatSHMDirty:
		var meta [8]byte
		if _, err := io.ReadFull(r, meta[:]); err != nil {
			return nil, err
		}
		pipeBytes += 8
		slotOffset := int(binary.LittleEndian.Uint32(meta[0:4]))
		rectCount := binary.LittleEndian.Uint32(meta[4:8])
		if rectCount > 4096 {
			return nil, fmt.Errorf("shm dirty rect count too large: %d", rectCount)
		}
		frameBytes := int(w) * int(h) * 4
		if slotOffset < 0 || slotOffset+frameBytes > len(shm) {
			return nil, fmt.Errorf("shm slot [%d:%d] out of bounds (len=%d)", slotOffset, slotOffset+frameBytes, len(shm))
		}
		img := cloneOrAllocRGBA(prev, int(w), int(h))
		srcBase := shm[slotOffset : slotOffset+frameBytes]
		stride := int(w) * 4
		var rHdr [16]byte
		for i := uint32(0); i < rectCount; i++ {
			if _, err := io.ReadFull(r, rHdr[:]); err != nil {
				return nil, err
			}
			pipeBytes += 16
			rx := int(binary.LittleEndian.Uint32(rHdr[0:4]))
			ry := int(binary.LittleEndian.Uint32(rHdr[4:8]))
			rw := int(binary.LittleEndian.Uint32(rHdr[8:12]))
			rh := int(binary.LittleEndian.Uint32(rHdr[12:16]))
			if rx < 0 || ry < 0 || rw < 0 || rh < 0 || rx+rw > int(w) || ry+rh > int(h) {
				return nil, fmt.Errorf("shm dirty rect out of bounds: (%d,%d,%d,%d) in %dx%d", rx, ry, rw, rh, w, h)
			}
			rowBytes := rw * 4
			for row := 0; row < rh; row++ {
				off := (ry+row)*stride + rx*4
				copySwizzleBGRA(img.Pix[off:off+rowBytes], srcBase[off:off+rowBytes])
			}
		}
		return &Frame{
			SizeGen:   sizeGen,
			NavGen:    navGen,
			Width:     int(w),
			Height:    int(h),
			Scale:     scale,
			Format:    format,
			PipeBytes: pipeBytes,
			Image:     img,
		}, nil

	default:
		return nil, fmt.Errorf("unsupported frame pixel format %d", format)
	}
}

func cloneOrAllocRGBA(prev *image.RGBA, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if prev != nil && prev.Rect.Dx() == w && prev.Rect.Dy() == h {
		copy(img.Pix, prev.Pix)
	}
	return img
}

func swizzleBGRA(pix []byte) {
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2] = pix[i+2], pix[i]
	}
}

func copySwizzleBGRA(dst, src []byte) {
	for i := 0; i < len(src); i += 4 {
		dst[i] = src[i+2]
		dst[i+1] = src[i+1]
		dst[i+2] = src[i]
		dst[i+3] = src[i+3]
	}
}
