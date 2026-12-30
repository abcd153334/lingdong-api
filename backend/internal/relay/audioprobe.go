package relay

import (
	"bytes"
	"encoding/binary"
)

// 本文件从音频字节里读出**时长**（秒），供按秒计费使用。
//
// 为什么必须自己读头：按秒计费的唯一正确口径是"产物有多长"，
// 而请求参数（要多少秒）与产物（实际多少秒）经常不一致——
// 上游会把文本切成多段、会自动续尾静音、会在长文本上截断。
// 没有真实时长就只能退回"按次/按字"，长短文本混用必然错账。
//
// 覆盖范围与取舍：
//   - WAV：读 fmt 块算 byteRate，再除 data 块长度 —— 精确；
//   - FLAC：读 STREAMINFO 的 sampleRate 与 totalSamples —— 精确；
//   - MP3：优先 Xing/Info 帧数（VBR/CBR 精确）；完整字节且无 Xing/Info 时顺序帧扫描；
//     仅有头部且无 Xing/Info 时按首帧比特率估算（VBR 可能高估或低估）；
//   - Ogg Opus：完整字节取末页 granule —— 精确；
//   - 其它（m4a/webm/aac 裸流）：返回 0，由调用方按字节估算兜底；校验只在探测到超限时
//     拒绝，不会因为探测不到而误拒。

// AudioDurationSecs 返回**完整**音频字节的时长（秒），识别不了返回 0。
func AudioDurationSecs(body []byte) int64 {
	return AudioDurationSecsSized(body, int64(len(body)))
}

// AudioDurationSecsSized 只凭**头部若干字节 + 产物总字节数**算时长。
//
// 为什么需要这个变体：TTS 的响应是几十 MB 的二进制体，网关边收边发（不整段落内存），
// 拿不到完整字节；但 RIFF 的 data 块长度、FLAC 的 STREAMINFO、MP3 的总字节数
// 都在头部（或可由 Content-Length 得到）里就写着。不这么算，按秒计费的音频走
// 内置适配器时永远探测不到时长 → 全部落到最低消费，长文本系统性少收。
//
// total 是产物应有的总字节数（HTTP Content-Length；未知时传 0）：
//   - WAV/FLAC 不依赖它（长度写在头里）；
//   - MP3 依赖它（比特率 × 字节数），未知时返回 0 而不是拿头部长度去算，
//     否则 4 KB 的头部会被算成 0.25 秒。
func AudioDurationSecsSized(head []byte, total int64) int64 {
	if len(head) < 16 {
		return 0
	}
	if total < 0 || (total > 0 && total < int64(len(head))) {
		// total 不可信（负数，或比已读到的头部还小）：当成"未知"而不是就地纠正。
		//
		// 为什么不是"取 max(total, len(head))"：那等于把 8 KiB 头部当成整个产物，
		// WAV 会被算成 0.5 秒、MP3 会被算成 0.25 秒 —— 看起来确定、实际错两个数量级。
		// 未知就返回 0，由计费层按文本估算并打标记。
		total = 0
	}
	if d := wavDuration(head, total); d > 0 {
		return d
	}
	if d := flacDuration(head); d > 0 {
		return d
	}
	if d := mp3Duration(head, total); d > 0 {
		return d
	}
	if d := oggOpusDuration(head); d > 0 {
		return d
	}
	return 0
}

// wavDuration 解析 RIFF/WAVE：时长 = data 块长度 / byteRate。
//
// total 是产物总字节数：data 块声明长度未知（流式写出的 WAV 常见 size=0 或
// 0xFFFFFFFF）时用它减去 data 起始偏移。
func wavDuration(b []byte, total int64) int64 {
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return 0
	}
	var byteRate uint32
	var dataLen uint32
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := binary.LittleEndian.Uint32(b[off+4 : off+8])
		body := off + 8
		switch id {
		case "fmt ":
			if size >= 16 && body+12 <= len(b) {
				// byteRate 在 fmt 块的第 8..11 字节（channels×sampleRate×bits/8）。
				byteRate = binary.LittleEndian.Uint32(b[body+8 : body+12])
			}
		case "data":
			known := total > int64(body)
			avail := total - int64(body)
			switch {
			case size != 0 && size != 0xFFFFFFFF:
				// 头部声明了长度：以声明为准；只有 total 更小（上游截断）时才以 total 为准，
				// 否则会把截断的产物按完整时长收费。
				if known && int64(size) > avail {
					dataLen = uint32(avail)
				} else {
					dataLen = size
				}
			case known:
				// 长度未知（流式写出的 WAV 常见）：按「总字节数 - data 起始偏移」算。
				dataLen = uint32(avail)
			default:
				dataLen = 0
			}
		}
		if size == 0 || size == 0xFFFFFFFF {
			break
		}
		// 块按偶数字节对齐。
		off = body + int(size) + int(size&1)
	}
	if byteRate == 0 || dataLen == 0 {
		return 0
	}
	return roundSecs(float64(dataLen) / float64(byteRate))
}

// flacDuration 解析 fLaC 的 STREAMINFO：时长 = totalSamples / sampleRate。
func flacDuration(b []byte) int64 {
	if len(b) < 42 || string(b[0:4]) != "fLaC" {
		return 0
	}
	// 第一个元数据块必须是 STREAMINFO（type 0），头部 4 字节 + 34 字节数据。
	hdr := b[4:8]
	if hdr[0]&0x7F != 0 {
		return 0
	}
	data := b[8:42]
	// sampleRate 占 20 bit（data[10] 起的最高 20 位）。
	sampleRate := uint32(data[10])<<12 | uint32(data[11])<<4 | uint32(data[12])>>4
	if sampleRate == 0 {
		return 0
	}
	totalSamples := uint64(data[13]&0x0F)<<32 | uint64(data[14])<<24 | uint64(data[15])<<16 |
		uint64(data[16])<<8 | uint64(data[17])
	if totalSamples == 0 {
		return 0
	}
	return roundSecs(float64(totalSamples) / float64(sampleRate))
}

// mp3Bitrates 是 MPEG1 Layer3 的比特率表（kbps，索引 = 头里的 4 bit）。
var mp3Bitrates = [...]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}

// mp3BitratesV2 是 MPEG2 / MPEG2.5 Layer3 的比特率表。
var mp3BitratesV2 = [...]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}

// mp3SampleRates 是 MPEG1 的采样率表。
var mp3SampleRates = [...]int{44100, 48000, 32000, 0}

// mp3SampleRatesV2 / mp3SampleRatesV25 是 MPEG2 / MPEG2.5 的采样率表。
var mp3SampleRatesV2 = [...]int{22050, 24000, 16000, 0}
var mp3SampleRatesV25 = [...]int{11025, 12000, 8000, 0}

// mp3FrameHeader 是 MP3 帧头的必要字段（MPEG1/2/2.5 Layer3）。
type mp3FrameHeader struct {
	version     int // 3=MPEG1, 2=MPEG2, 0=MPEG2.5
	sampleRate  int
	bitrateKbps int
	padding     int
	channelMode int // 0=立体声 1=联合立体声 2=双声道 3=单声道
}

// parseMP3FrameHeader 解析 4 字节帧头；仅支持 Layer3，非法/保留值返回 false。
func parseMP3FrameHeader(b []byte) (mp3FrameHeader, bool) {
	var h mp3FrameHeader
	if len(b) < 4 || b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return h, false
	}
	h.version = int((b[1] >> 3) & 0x03)
	layer := (b[1] >> 1) & 0x03
	if layer != 1 {
		return h, false
	}
	bitrateIdx := int((b[2] >> 4) & 0x0F)
	rateIdx := int((b[2] >> 2) & 0x03)
	h.padding = int((b[2] >> 1) & 0x01)
	h.channelMode = int((b[3] >> 6) & 0x03)
	switch h.version {
	case 3:
		h.bitrateKbps, h.sampleRate = mp3Bitrates[bitrateIdx], mp3SampleRates[rateIdx]
	case 2:
		h.bitrateKbps, h.sampleRate = mp3BitratesV2[bitrateIdx], mp3SampleRatesV2[rateIdx]
	case 0:
		h.bitrateKbps, h.sampleRate = mp3BitratesV2[bitrateIdx], mp3SampleRatesV25[rateIdx]
	default:
		return h, false
	}
	if h.bitrateKbps == 0 || h.sampleRate == 0 {
		return h, false
	}
	return h, true
}

// mp3Duration 解析 MP3 时长（秒）：Xing/Info 帧数优先（VBR/CBR 精确）；
// 完整字节且无 Xing/Info 时顺序帧扫描；仅有头部时退回首帧比特率估算。
//
// 跳过 ID3v2 头再找同步字：音频前面普遍带一段标签，直接扫会读到标签里的假同步字。
// VBR 文件首帧常是低码率帧（如 32kbps），只按首帧码率 × 总字节会把 4 分钟音频
// 算成 20 分钟；因此必须优先读 Xing/Info 或扫描完整帧序列。
func mp3Duration(b []byte, total int64) int64 {
	off := 0
	if len(b) > 10 && string(b[0:3]) == "ID3" {
		size := int(b[6]&0x7F)<<21 | int(b[7]&0x7F)<<14 | int(b[8]&0x7F)<<7 | int(b[9]&0x7F)
		off = 10 + size
	}
	if off < 0 || off+4 > len(b) {
		return 0
	}
	h, ok := parseMP3FrameHeader(b[off:])
	if !ok {
		return 0
	}
	if d := mp3XingDuration(b, off, h); d > 0 {
		return d
	}
	if total == int64(len(b)) {
		if d := mp3FrameScanDuration(b, off); d > 0 {
			return d
		}
	}
	bytes := total - int64(off)
	if bytes <= 0 {
		return 0
	}
	return roundSecs(float64(bytes*8) / float64(h.bitrateKbps*1000))
}

// mp3XingDuration 读取 LAME Xing/Info 头里的帧数（VBR 与 CBR 的精确时长来源）。
//
// 偏移：首帧头(4) + 可选 CRC(2，protection bit=0 时存在) + sideInfo。
// sideInfo：MPEG1 立体声族=32/单声道=17；MPEG2/2.5 立体声族=17/单声道=9。
func mp3XingDuration(b []byte, off int, h mp3FrameHeader) int64 {
	crc := 0
	if b[off+1]&0x01 == 0 {
		crc = 2
	}
	sideInfo := 17
	if h.version == 3 {
		sideInfo = 32
		if h.channelMode == 3 {
			sideInfo = 17
		}
	} else if h.channelMode == 3 {
		sideInfo = 9
	}
	pos := off + 4 + crc + sideInfo
	if pos+12 > len(b) {
		return 0
	}
	tag := string(b[pos : pos+4])
	if tag != "Xing" && tag != "Info" {
		return 0
	}
	flags := binary.BigEndian.Uint32(b[pos+4 : pos+8])
	if flags&0x01 == 0 {
		return 0
	}
	frames := binary.BigEndian.Uint32(b[pos+8 : pos+12])
	if frames == 0 {
		return 0
	}
	samplesPerFrame := 1152
	if h.version != 3 {
		samplesPerFrame = 576
	}
	return roundSecs(float64(uint64(frames)*uint64(samplesPerFrame)) / float64(h.sampleRate))
}

// mp3FrameScanDuration 顺序扫描完整 MP3 帧序列（无 Xing/Info 的 VBR 兜底）。
//
// 只有连续帧覆盖到文件尾部（允许 128B ID3v1 尾巴）才返回结果；遇到非法同步/截断
// 返回 0，由调用方回退首帧比特率估算，避免把"帧头 + 垃圾"误当成完整音频。
func mp3FrameScanDuration(b []byte, start int) int64 {
	off := start
	end := len(b)
	if end >= 128 && string(b[end-128:end-125]) == "TAG" {
		end -= 128
	}
	frames := 0
	var first mp3FrameHeader
	for off < end {
		h, ok := parseMP3FrameHeader(b[off:])
		if !ok {
			return 0
		}
		if frames == 0 {
			first = h
		}
		frameLen := 144 * h.bitrateKbps * 1000 / h.sampleRate
		if h.version != 3 {
			frameLen = 72 * h.bitrateKbps * 1000 / h.sampleRate
		}
		frameLen += h.padding
		if frameLen <= 0 || off+frameLen > end {
			return 0
		}
		frames++
		off += frameLen
	}
	if frames == 0 {
		return 0
	}
	samplesPerFrame := 1152
	if first.version != 3 {
		samplesPerFrame = 576
	}
	return roundSecs(float64(frames*samplesPerFrame) / float64(first.sampleRate))
}

// oggOpusDuration 从 Ogg Opus 最后一页的 granule position 取时长（Opus 固定 48kHz 时钟）。
//
// 需要完整文件（最后一页在尾部）；只拿到头部片段时返回 0，由调用方决定是否整段读取。
func oggOpusDuration(b []byte) int64 {
	if len(b) < 28 || string(b[0:4]) != "OggS" {
		return 0
	}
	// 文件头校验：OpusHead 出现在第一页 payload 中。
	headLen := len(b)
	if headLen > 512 {
		headLen = 512
	}
	if !bytes.Contains(b[:headLen], []byte("OpusHead")) {
		return 0
	}
	// 从尾部向前找合法的 Ogg 页头：要求 version=0 且 granule>0，避免音频载荷里的
	// 假 "OggS" 同步字被误当成末页。
	for idx := len(b) - 4; idx >= 0; idx-- {
		if b[idx] != 'O' || b[idx+1] != 'g' || b[idx+2] != 'g' || b[idx+3] != 'S' {
			continue
		}
		if idx+14 > len(b) || b[idx+4] != 0 {
			continue
		}
		granule := int64(b[idx+6]) | int64(b[idx+7])<<8 | int64(b[idx+8])<<16 | int64(b[idx+9])<<24 |
			int64(b[idx+10])<<32 | int64(b[idx+11])<<40 | int64(b[idx+12])<<48 | int64(b[idx+13])<<56
		if granule <= 0 {
			continue
		}
		return roundSecs(float64(granule) / 48000.0)
	}
	return 0
}

// roundSecs 四舍五入到整秒并至少 1 秒。
func roundSecs(f float64) int64 {
	if f <= 0 {
		return 0
	}
	n := int64(f + 0.5)
	if n < 1 {
		n = 1
	}
	return n
}
