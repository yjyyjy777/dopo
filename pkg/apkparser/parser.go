package apkparser

import (
	"archive/zip"
	"encoding/binary"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// ApkMetadata 解析出的 MDM APK 关键元数据
type ApkMetadata struct {
	FilePath       string   `json:"filePath"`
	FileName       string   `json:"fileName"`
	PackageName    string   `json:"packageName"`
	VersionName    string   `json:"versionName"`
	VersionCode    int64    `json:"versionCode"`
	TestOnly       bool     `json:"testOnly"`
	AdminReceivers []string `json:"adminReceivers"` // 完整组件格式: com.example.mdm/.AdminReceiver
}

const (
	chunkStringPool   = 0x0001
	chunkResourceMap  = 0x0180
	chunkStartElement = 0x0102
	chunkEndElement   = 0x0103

	attrIDLabel       = 0x01010001
	attrIDName        = 0x01010003
	attrIDPermission  = 0x01010006
	attrIDVersionCode = 0x0101021b
	attrIDVersionName = 0x0101021c
	attrIDTestOnly    = 0x01010272

	typeString  = 0x03
	typeIntDec  = 0x10
	typeIntHex  = 0x11
	typeBoolean = 0x12
)

// ParseAPK 解析本地 APK 文件中的 AndroidManifest.xml，提取包名、版本与所有 DeviceAdminReceiver 组件
func ParseAPK(apkPath string) (*ApkMetadata, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return nil, fmt.Errorf("无法打开 APK 文件: %w", err)
	}
	defer zr.Close()

	var manifestData []byte
	for _, f := range zr.File {
		if f.Name == "AndroidManifest.xml" {
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("读取 AndroidManifest.xml 失败: %w", err)
			}
			manifestData, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, fmt.Errorf("读取 AndroidManifest.xml 内容失败: %w", err)
			}
			break
		}
	}

	if len(manifestData) == 0 {
		return nil, fmt.Errorf("APK 中未找到 AndroidManifest.xml")
	}

	meta, err := parseManifestAXML(manifestData)
	if err != nil {
		return nil, err
	}
	meta.FilePath = apkPath
	meta.FileName = filepath.Base(apkPath)
	return meta, nil
}

type xmlAttr struct {
	name     string
	resID    uint32
	strVal   string
	intVal   uint32
	dataType uint8
}

func parseManifestAXML(buf []byte) (*ApkMetadata, error) {
	if len(buf) < 8 {
		return nil, fmt.Errorf("AndroidManifest.xml 数据长度异常")
	}

	meta := &ApkMetadata{
		AdminReceivers: []string{},
	}

	var stringsPool []string
	var resIDs []uint32

	// 追踪当前 receiver 状态
	inReceiver := false
	currentReceiverName := ""
	currentReceiverPerm := ""
	currentReceiverHasAdminAction := false
	var allReceivers []string

	offset := 8 // 跳过 8 字节文件头
	for offset+8 <= len(buf) {
		chunkType := binary.LittleEndian.Uint16(buf[offset : offset+2])
		headerSize := int(binary.LittleEndian.Uint16(buf[offset+2 : offset+4]))
		chunkSize := int(binary.LittleEndian.Uint32(buf[offset+4 : offset+8]))

		if chunkSize <= 0 || offset+chunkSize > len(buf) {
			break
		}
		chunk := buf[offset : offset+chunkSize]

		switch chunkType {
		case chunkStringPool:
			stringsPool = parseStringPool(chunk, headerSize)

		case chunkResourceMap:
			if headerSize >= 8 && chunkSize >= headerSize {
				count := (chunkSize - headerSize) / 4
				resIDs = make([]uint32, count)
				for i := 0; i < count; i++ {
					pos := headerSize + i*4
					resIDs[i] = binary.LittleEndian.Uint32(chunk[pos : pos+4])
				}
			}

		case chunkStartElement:
			if len(chunk) < 36 {
				break
			}
			nameIdx := binary.LittleEndian.Uint32(chunk[20:24])
			tagName := getString(stringsPool, nameIdx)

			attrStart := int(binary.LittleEndian.Uint16(chunk[24:26])) + 16
			attrSize := int(binary.LittleEndian.Uint16(chunk[26:28]))
			attrCount := int(binary.LittleEndian.Uint16(chunk[28:30]))
			if attrSize == 0 {
				attrSize = 20
			}

			attrs := make([]xmlAttr, 0, attrCount)
			for i := 0; i < attrCount; i++ {
				aPos := attrStart + i*attrSize
				if aPos+20 > len(chunk) {
					break
				}
				aNameIdx := binary.LittleEndian.Uint32(chunk[aPos+4 : aPos+8])
				rawValIdx := binary.LittleEndian.Uint32(chunk[aPos+8 : aPos+12])
				dType := chunk[aPos+15]
				dVal := binary.LittleEndian.Uint32(chunk[aPos+16 : aPos+20])

				var resID uint32
				if int(aNameIdx) < len(resIDs) {
					resID = resIDs[aNameIdx]
				}
				aName := getString(stringsPool, aNameIdx)
				strVal := ""
				if rawValIdx != 0xFFFFFFFF {
					strVal = getString(stringsPool, rawValIdx)
				} else if dType == typeString {
					strVal = getString(stringsPool, dVal)
				}

				attrs = append(attrs, xmlAttr{
					name:     aName,
					resID:    resID,
					strVal:   strVal,
					intVal:   dVal,
					dataType: dType,
				})
			}

			switch tagName {
			case "manifest":
				for _, a := range attrs {
					if a.name == "package" && a.strVal != "" {
						meta.PackageName = a.strVal
					} else if a.name == "versionCode" || a.resID == attrIDVersionCode {
						meta.VersionCode = int64(a.intVal)
					} else if a.name == "versionName" || a.resID == attrIDVersionName {
						if a.strVal != "" {
							meta.VersionName = a.strVal
						}
					}
				}

			case "application":
				for _, a := range attrs {
					if a.name == "testOnly" || a.resID == attrIDTestOnly {
						if a.intVal != 0 || strings.EqualFold(a.strVal, "true") {
							meta.TestOnly = true
						}
					}
				}

			case "receiver":
				inReceiver = true
				currentReceiverName = ""
				currentReceiverPerm = ""
				currentReceiverHasAdminAction = false
				for _, a := range attrs {
					if a.name == "name" || a.resID == attrIDName {
						currentReceiverName = a.strVal
					} else if a.name == "permission" || a.resID == attrIDPermission {
						currentReceiverPerm = a.strVal
					}
				}
				if currentReceiverName != "" {
					allReceivers = append(allReceivers, currentReceiverName)
				}

			case "action":
				if inReceiver {
					for _, a := range attrs {
						if (a.name == "name" || a.resID == attrIDName) &&
							(a.strVal == "android.app.action.DEVICE_ADMIN_ENABLED" ||
								a.strVal == "android.app.action.PROFILE_PROVISIONING_COMPLETE") {
							currentReceiverHasAdminAction = true
						}
					}
				}

			case "meta-data":
				if inReceiver {
					for _, a := range attrs {
						if (a.name == "name" || a.resID == attrIDName) && a.strVal == "android.app.device_admin" {
							currentReceiverHasAdminAction = true
						}
					}
				}
			}

		case chunkEndElement:
			if len(chunk) >= 24 {
				nameIdx := binary.LittleEndian.Uint32(chunk[20:24])
				tagName := getString(stringsPool, nameIdx)
				if tagName == "receiver" && inReceiver {
					isBindDeviceAdmin := currentReceiverPerm == "android.permission.BIND_DEVICE_ADMIN"
					if currentReceiverName != "" && (isBindDeviceAdmin || currentReceiverHasAdminAction) {
						comp := formatComponent(meta.PackageName, currentReceiverName)
						if !containsStr(meta.AdminReceivers, comp) {
							meta.AdminReceivers = append(meta.AdminReceivers, comp)
						}
					}
					inReceiver = false
				}
			}
		}

		offset += chunkSize
	}

	// 兜底：若某些加固或特殊打包 APK 的 Receiver 未命中标准过滤，但存在名字含 Admin/DeviceOwner/DPM 的 Receiver
	if len(meta.AdminReceivers) == 0 && len(allReceivers) > 0 {
		for _, r := range allReceivers {
			lower := strings.ToLower(r)
			if strings.Contains(lower, "admin") || strings.Contains(lower, "dpm") || strings.Contains(lower, "owner") || strings.Contains(lower, "mdm") {
				comp := formatComponent(meta.PackageName, r)
				if !containsStr(meta.AdminReceivers, comp) {
					meta.AdminReceivers = append(meta.AdminReceivers, comp)
				}
			}
		}
	}

	return meta, nil
}

func formatComponent(pkg, cls string) string {
	cls = strings.TrimSpace(cls)
	if pkg == "" {
		return cls
	}
	if strings.HasPrefix(cls, ".") {
		return pkg + "/" + cls
	}
	if !strings.Contains(cls, ".") {
		return pkg + "/." + cls
	}
	if strings.HasPrefix(cls, pkg+".") {
		return pkg + "/" + strings.TrimPrefix(cls, pkg)
	}
	return pkg + "/" + cls
}

func containsStr(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

func getString(pool []string, idx uint32) string {
	if int(idx) >= 0 && int(idx) < len(pool) {
		return pool[idx]
	}
	return ""
}

func parseStringPool(chunk []byte, headerSize int) []string {
	if len(chunk) < 28 {
		return nil
	}
	stringCount := int(binary.LittleEndian.Uint32(chunk[8:12]))
	flags := binary.LittleEndian.Uint32(chunk[16:20])
	stringsStart := int(binary.LittleEndian.Uint32(chunk[20:24]))
	isUTF8 := (flags & (1 << 8)) != 0

	result := make([]string, stringCount)
	for i := 0; i < stringCount; i++ {
		offPos := headerSize + i*4
		if offPos+4 > len(chunk) {
			break
		}
		strOffset := stringsStart + int(binary.LittleEndian.Uint32(chunk[offPos:offPos+4]))
		if strOffset < 0 || strOffset >= len(chunk) {
			continue
		}
		if isUTF8 {
			result[i] = decodeUTF8String(chunk[strOffset:])
		} else {
			result[i] = decodeUTF16String(chunk[strOffset:])
		}
	}
	return result
}

func decodeUTF8String(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	// 跳过 UTF-16 字符数 varint
	idx := 0
	if b[idx]&0x80 != 0 {
		idx += 2
	} else {
		idx += 1
	}
	if idx >= len(b) {
		return ""
	}
	// 读取 UTF-8 字节长度 varint
	var byteLen int
	if b[idx]&0x80 != 0 {
		if idx+1 >= len(b) {
			return ""
		}
		byteLen = int(b[idx]&0x7F)<<8 | int(b[idx+1])
		idx += 2
	} else {
		byteLen = int(b[idx])
		idx += 1
	}
	if idx+byteLen > len(b) {
		byteLen = len(b) - idx
	}
	if byteLen <= 0 {
		return ""
	}
	return string(b[idx : idx+byteLen])
}

func decodeUTF16String(b []byte) string {
	if len(b) < 2 {
		return ""
	}
	u0 := binary.LittleEndian.Uint16(b[0:2])
	idx := 2
	charLen := int(u0)
	if u0&0x8000 != 0 {
		if len(b) < 4 {
			return ""
		}
		u1 := binary.LittleEndian.Uint16(b[2:4])
		charLen = (int(u0&0x7FFF) << 16) | int(u1)
		idx = 4
	}
	if idx+charLen*2 > len(b) {
		charLen = (len(b) - idx) / 2
	}
	if charLen <= 0 {
		return ""
	}
	u16s := make([]uint16, charLen)
	for i := 0; i < charLen; i++ {
		u16s[i] = binary.LittleEndian.Uint16(b[idx+i*2 : idx+i*2+2])
	}
	return string(utf16.Decode(u16s))
}
