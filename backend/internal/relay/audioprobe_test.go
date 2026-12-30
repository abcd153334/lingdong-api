package relay

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// buildWAV 造一段最小的 16-bit PCM WAV（byteRate = 8000B/s）。
func buildWAV(dataLen int, byteRate uint32) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+dataLen))
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&b, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(&b, binary.LittleEndian, uint32(8000))
	_ = binary.Write(&b, binary.LittleEndian, byteRate)
	_ = binary.Write(&b, binary.LittleEndian, uint16(2)) // block align
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(dataLen))
	b.Write(make([]byte, dataLen))
	return b.Bytes()
}

// TestAudioDurationWAV 锁死按秒计费的时长来源：WAV 头 → 秒数。
//
// 8000B/s × 3.0s = 24000B → 3 秒；尾数 0.6 秒必须四舍五入到 4 秒（截断会系统性少收）。
func TestAudioDurationWAV(t *testing.T) {
	cases := []struct {
		name string
		data int
		want int64
	}{
		{"3 秒", 24000, 3},
		{"3.6 秒进位", 28800, 4},
		{"不足 1 秒按 1 秒", 800, 1},
	}
	for _, c := range cases {
		if got := AudioDurationSecs(buildWAV(c.data, 8000)); got != c.want {
			t.Fatalf("%s：时长应为 %d，实际 %d", c.name, c.want, got)
		}
	}
}

// TestAudioDurationFLAC 锁死 FLAC 的 STREAMINFO 解析（TTS 常见的无损输出）。
func TestAudioDurationFLAC(t *testing.T) {
	// sampleRate=44100, totalSamples=88200 → 2 秒。
	stream := make([]byte, 34)
	stream[10] = byte((44100 >> 12) & 0xFF)
	stream[11] = byte((44100 >> 4) & 0xFF)
	stream[12] = byte((44100 << 4) & 0xF0)
	total := uint64(88200)
	stream[13] = byte(total>>32) & 0x0F
	stream[14] = byte(total >> 24)
	stream[15] = byte(total >> 16)
	stream[16] = byte(total >> 8)
	stream[17] = byte(total)

	body := append([]byte{'f', 'L', 'a', 'C', 0x00, 0x00, 0x00, 34}, stream...)
	if got := AudioDurationSecs(body); got != 2 {
		t.Fatalf("FLAC 时长应为 2 秒，实际 %d", got)
	}
}

// TestAudioDurationUnknownReturnsZero 锁死"认不出就别猜"：
// 返回 0 让结算走最低消费 + anomaly，而不是把随机字节算成 17 秒。
func TestAudioDurationUnknownReturnsZero(t *testing.T) {
	if got := AudioDurationSecs([]byte("not an audio file at all")); got != 0 {
		t.Fatalf("不可识别格式应返回 0，实际 %d", got)
	}
	if got := AudioDurationSecs(nil); got != 0 {
		t.Fatalf("空体应返回 0，实际 %d", got)
	}
}

// TestAudioDurationSizedHeadOnly 锁死「只凭头部 + Content-Length 也能算时长」。
//
// 这条是内置适配器（流式转发 TTS）按秒计费的前提：以前整段落内存才探得到，
// 长文本朗读会撞 8 MiB 上限；现在只窥探 8 KiB 头，就必须仍然算得对。
func TestAudioDurationSizedHeadOnly(t *testing.T) {
	full := buildWAV(28800, 8000) // 3.6 秒 → 4 秒
	head := full[:4096]

	// WAV 的 data 块长度写在头里：不给 total 也能算。
	if got := AudioDurationSecsSized(head, 0); got != 4 {
		t.Fatalf("WAV 头部应算出 4 秒，实际 %d", got)
	}
	// 给了 total 也必须一致（不能因为 total 参与而变成别的数）。
	if got := AudioDurationSecsSized(head, int64(len(full))); got != 4 {
		t.Fatalf("WAV 头部 + total 应算出 4 秒，实际 %d", got)
	}

	// 流式写出的 WAV 常把 data size 写成 0（长度未知）：此时只能靠 total。
	unknown := buildWAV(28800, 8000)
	binary.LittleEndian.PutUint32(unknown[40:44], 0)
	if got := AudioDurationSecsSized(unknown[:4096], 0); got != 0 {
		t.Fatalf("data 长度未知且没有 total 时应返回 0（不能拿头部长度冒充总长），实际 %d", got)
	}
	if got := AudioDurationSecsSized(unknown[:4096], int64(len(unknown))); got != 4 {
		t.Fatalf("data 长度未知但给了 total 应算出 4 秒，实际 %d", got)
	}
}

// TestAudioDurationMP3NeedsTotal 锁死 MP3 的「没有总长就别猜」。
//
// 首帧比特率 × 总字节数才是时长。拿 4 KiB 头部去算会得到「0.25 秒」这种
// 看起来很确定、实际错两个数量级的数字 —— 那比返回 0（走兜底）更危险。
func TestAudioDurationMP3NeedsTotal(t *testing.T) {
	// MPEG1 Layer3、128kbps、44.1kHz 的首帧头。
	frame := []byte{0xFF, 0xFB, 0x90, 0x00}
	head := make([]byte, 4096)
	copy(head, frame)

	if got := AudioDurationSecsSized(head, 0); got != 0 {
		t.Fatalf("MP3 没有总字节数时应返回 0，实际 %d", got)
	}
	// 128kbps → 16000 B/s；32000 字节 = 2 秒。
	if got := AudioDurationSecsSized(head, 32000); got != 2 {
		t.Fatalf("MP3 给了总字节数应算出 2 秒，实际 %d", got)
	}
}

// TestAudioDurationMP3MPEG2 锁死千问 TTS 常见的 MPEG2 Layer3（24kHz）时长识别。
func TestAudioDurationMP3MPEG2(t *testing.T) {
	// 0xFF 0xF3：MPEG2 Layer3；0x84：64kbps（V2 表索引 8）、24kHz（索引 1）。
	head := make([]byte, 4096)
	copy(head, []byte{0xFF, 0xF3, 0x84, 0x00})
	// 64kbps = 8000 B/s；16000 字节 = 2 秒。
	if got := AudioDurationSecsSized(head, 16000); got != 2 {
		t.Fatalf("MPEG2 Layer3 应算出 2 秒，实际 %d", got)
	}
}

// TestAudioDurationOggOpus 锁死 Ogg Opus 尾部 granule 时长识别。
func TestAudioDurationOggOpus(t *testing.T) {
	buf := make([]byte, 64)
	copy(buf[0:], "OggS")
	copy(buf[20:], "OpusHead")
	copy(buf[32:], "OggS")
	// granule 位于页头偏移 +6，Opus 固定 48kHz：96000 = 2 秒。
	binary.LittleEndian.PutUint64(buf[38:46], 96000)
	if got := AudioDurationSecs(buf); got != 2 {
		t.Fatalf("Ogg Opus 应算出 2 秒，实际 %d", got)
	}
	// 只有头部片段（没有尾页）时应返回 0，由调用方决定是否整段读取。
	if got := AudioDurationSecs(buf[:32]); got != 0 {
		t.Fatalf("缺尾页时应返回 0，实际 %d", got)
	}
}

// TestAudioDurationSizedClampsTotal 锁死「total 小于已读头长度」的自愈。
//
// 调用方把 total 传小（例如只算了剩余部分）时，绝不能算出负的 data 长度。
func TestAudioDurationSizedClampsTotal(t *testing.T) {
	full := buildWAV(8000, 8000)
	if got := AudioDurationSecsSized(full, 10); got != 1 {
		t.Fatalf("total 小于头部长度时应以头部为准算出 1 秒，实际 %d", got)
	}
}

// buildXingMP3 造一段 MPEG1 Layer3 48kHz 立体声 32kbps 首帧 + Xing/Info 头。
// id3Size 是 ID3v2 负载长度（真实文件 106 字节使首帧从 116 开始）；withCRC 模拟 protection=0。
func buildXingMP3(id3Size int, withCRC bool, tag string, frames uint32) []byte {
	var b bytes.Buffer
	if id3Size > 0 {
		hdr := make([]byte, 10+id3Size)
		copy(hdr, "ID3")
		hdr[3], hdr[4], hdr[5] = 3, 0, 0
		hdr[6] = byte((id3Size >> 21) & 0x7F)
		hdr[7] = byte((id3Size >> 14) & 0x7F)
		hdr[8] = byte((id3Size >> 7) & 0x7F)
		hdr[9] = byte(id3Size & 0x7F)
		b.Write(hdr)
	}
	off := b.Len()
	// MPEG1 Layer3，bitrateIdx=1(32kbps)，rateIdx=1(48kHz)，stereo。
	first := []byte{0xFF, 0xFB, 0x14, 0x00}
	if withCRC {
		first[1] = 0xFA // protection bit=0，帧头后跟 2 字节 CRC
	}
	b.Write(first)
	if withCRC {
		b.Write([]byte{0, 0})
	}
	b.Write(make([]byte, 32)) // MPEG1 立体声 sideInfo
	var xing [16]byte
	copy(xing[0:4], tag)
	binary.BigEndian.PutUint32(xing[4:8], 3) // flags: frames + bytes
	binary.BigEndian.PutUint32(xing[8:12], frames)
	binary.BigEndian.PutUint32(xing[12:16], 0)
	b.Write(xing[:])
	if frameLen := 144 * 32000 / 48000; b.Len()-off < frameLen {
		b.Write(make([]byte, frameLen-(b.Len()-off)))
	}
	b.Write(make([]byte, 5000)) // 模拟后续音频体
	return b.Bytes()
}

// TestAudioDurationMP3XingVBR 锁死 VBR MP3 不再被首帧低码率放大：
// frames=9355 @48kHz → 9355×1152/48000≈224.52s → 225 秒。
func TestAudioDurationMP3XingVBR(t *testing.T) {
	plain := buildXingMP3(0, false, "Xing", 9355)
	head := plain
	if len(head) > 65536 {
		head = head[:65536]
	}
	if got := AudioDurationSecsSized(head, int64(len(plain))); got != 225 {
		t.Fatalf("Xing VBR 应算出 225 秒，实际 %d", got)
	}
	withID3 := buildXingMP3(106, false, "Xing", 9355)
	if got := AudioDurationSecs(withID3); got != 225 {
		t.Fatalf("带 ID3v2 的 Xing VBR 应算出 225 秒，实际 %d", got)
	}
	// protection bit=0 时 Xing 偏移前移 2 字节 CRC，仍必须命中。
	withCRC := buildXingMP3(106, true, "Xing", 9355)
	if got := AudioDurationSecs(withCRC); got != 225 {
		t.Fatalf("带 CRC 的 Xing VBR 应算出 225 秒，实际 %d", got)
	}
	info := buildXingMP3(0, false, "Info", 1000)
	if got := AudioDurationSecs(info); got != 24 {
		t.Fatalf("Info 头应算出 24 秒，实际 %d", got)
	}
}

// buildCBRMP3Frames 造 N 个连续的 MPEG1 Layer3 128kbps/44.1kHz 帧（无 Xing）。
func buildCBRMP3Frames(n int, withID3v1 bool) []byte {
	frameLen := 144 * 128000 / 44100 // 417
	var b bytes.Buffer
	for i := 0; i < n; i++ {
		b.Write([]byte{0xFF, 0xFB, 0x90, 0x00})
		b.Write(make([]byte, frameLen-4))
	}
	if withID3v1 {
		tag := make([]byte, 128)
		copy(tag, "TAG")
		b.Write(tag)
	}
	return b.Bytes()
}

// TestAudioDurationMP3FullFrameScan 锁死无 Xing 的完整 VBR/ABR 文件按帧扫描计时。
func TestAudioDurationMP3FullFrameScan(t *testing.T) {
	full := buildCBRMP3Frames(100, true) // 100×1152/44100≈2.612s → 3 秒
	if got := AudioDurationSecs(full); got != 3 {
		t.Fatalf("完整帧扫描应算出 3 秒，实际 %d", got)
	}
	// 帧头 + 全零垃圾不是完整帧序列，必须回退首帧码率估算（32004B/16000Bps≈2 秒）。
	broken := append([]byte{0xFF, 0xFB, 0x90, 0x00}, make([]byte, 32000)...)
	if got := AudioDurationSecs(broken); got != 2 {
		t.Fatalf("非连续帧数据应回退码率估算得 2 秒，实际 %d", got)
	}
}

// TestAudioDurationOggOpusIgnoresFakeSync 锁死尾部假 OggS（version!=0）不会被当成末页。
func TestAudioDurationOggOpusIgnoresFakeSync(t *testing.T) {
	buf := make([]byte, 64)
	copy(buf[0:], "OggS")
	copy(buf[20:], "OpusHead")
	copy(buf[32:], "OggS")
	binary.LittleEndian.PutUint64(buf[38:46], 96000) // 2 秒
	buf = append(buf, []byte("OggS\x01\x00\x00\x00\x00\x00\x00\x00\x00")...)
	if got := AudioDurationSecs(buf); got != 2 {
		t.Fatalf("假 OggS 应被忽略并算出 2 秒，实际 %d", got)
	}
}
