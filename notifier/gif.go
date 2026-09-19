package notifier

// gifBlockExtension marks the start of an extension block
const gifBlockExtension = 0x21

// gifBlockImage marks the start of an image descriptor
const gifBlockImage = 0x2C

// gifBlockTrailer marks the end of a GIF stream
const gifBlockTrailer = 0x3B

// repeatGIF rewrites an animated GIF so that a single pass through the file plays
// its frames `times` times over.
//
// This exists because some chat clients - Feishu among them - play an animated
// image just once regardless of the loop count in the NETSCAPE2.0 extension.
// Repeating the frame sequence inside the file gets the animation shown several
// times without needing the client's cooperation.
//
// The input is returned unchanged whenever it cannot be parsed, so a malformed
// or non-GIF payload never loses its image.
func repeatGIF(data []byte, times int) []byte {
	if times < 2 || len(data) < 14 {
		return data
	}
	if magic := string(data[:6]); magic != "GIF87a" && magic != "GIF89a" {
		return data
	}

	// 6 byte header + 7 byte logical screen descriptor, then an optional global color table
	pos := 13
	if data[10]&0x80 != 0 {
		pos += 3 * (1 << ((data[10] & 0x07) + 1))
	}
	if pos >= len(data) {
		return data
	}

	// Walk to the first frame, so leading extension blocks (the NETSCAPE loop
	// extension) stay outside the repeated region
	frameStart := -1
	for pos < len(data) && frameStart < 0 {
		switch data[pos] {
		case gifBlockExtension:
			next, ok := gifSkipSubBlocks(data, pos+2)
			if !ok {
				return data
			}
			pos = next
		case gifBlockImage:
			frameStart = pos
		default:
			return data
		}
	}
	if frameStart < 0 {
		return data
	}

	// Walk to the trailer to find exactly where the frame sequence ends
	for pos = frameStart; pos < len(data); {
		switch data[pos] {
		case gifBlockExtension:
			next, ok := gifSkipSubBlocks(data, pos+2)
			if !ok {
				return data
			}
			pos = next
		case gifBlockImage:
			next, ok := gifSkipImage(data, pos)
			if !ok {
				return data
			}
			pos = next
		case gifBlockTrailer:
			frames := data[frameStart:pos]
			output := make([]byte, 0, len(data)+(times-1)*len(frames))
			output = append(output, data[:frameStart]...)
			for i := 0; i < times; i++ {
				output = append(output, frames...)
			}
			return append(output, gifBlockTrailer)
		default:
			return data
		}
	}
	return data
}

// gifSkipSubBlocks advances past a chain of sub-blocks, returning the offset just
// after the terminating zero-length block
func gifSkipSubBlocks(data []byte, pos int) (int, bool) {
	for pos < len(data) {
		size := int(data[pos])
		pos++
		if size == 0 {
			return pos, true
		}
		pos += size
	}
	return 0, false
}

// gifSkipImage advances past an image descriptor, its optional local color table
// and its LZW encoded pixel data
func gifSkipImage(data []byte, pos int) (int, bool) {
	if pos+10 > len(data) {
		return 0, false
	}
	packed := data[pos+9]
	pos += 10
	if packed&0x80 != 0 {
		pos += 3 * (1 << ((packed & 0x07) + 1))
	}
	if pos >= len(data) {
		return 0, false
	}
	pos++ // LZW minimum code size
	return gifSkipSubBlocks(data, pos)
}
