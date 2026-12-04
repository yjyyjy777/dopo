package uemclient

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// 辰尧 UEM 前端公共 RSA 公钥 (来源: /js/common/util.js)
const chenyaoRSAPublicKeyBase64 = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDnT734M3vPLiQTgyOew4VOclY25r5BDsNNhJKIOaoTHA7hwU416gXauuKmFZX525JSvm2r9C3wozy4dvbDESfghztzYK3x2nMHosuh1R3JPrbCfb3e5qJmV/Ai/hEYMWtSh+lP1OzFpZPyKaw6Wz0o//GEu13Y8+UhugTEtdCkmQIDAQAB"

// FetchRequest 尝试自动从 UEM 管理平台获取取消激活密码的请求参数
type FetchRequest struct {
	ServerURL     string `json:"serverUrl"`
	AdminUser     string `json:"adminUser"`     // 默认 admin
	AdminPass     string `json:"adminPass"`     // 默认 Cncy@1218
	TargetAccount string `json:"targetAccount"` // 手机绑定账号，如 test
	DeviceSerial  string `json:"deviceSerial"`  // 设备序列号，用于多机精准匹配 (serialNum)
	DeviceModel   string `json:"deviceModel"`   // 设备型号，辅助匹配
}

// FetchResult 自动获取结果
type FetchResult struct {
	Success        bool   `json:"success"`
	CancelPassword string `json:"cancelPassword"`
	NeedCaptcha    bool   `json:"needCaptcha"`
	Message        string `json:"message"`
}

func encryptChenyaoPwd(plain string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(chenyaoRSAPublicKeyBase64)
	if err != nil {
		return "", err
	}
	pubAny, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return "", err
	}
	pubKey, ok := pubAny.(*rsa.PublicKey)
	if !ok {
		return "", fmt.Errorf("RSA 公钥格式异常")
	}
	cipherBytes, err := rsa.EncryptPKCS1v15(rand.Reader, pubKey, []byte(plain))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(cipherBytes), nil
}

// TryAutoFetchCancelPassword 自动按辰尧 UEM 官方 RSA 登录协议登录后台并查询目标账号关联设备的取消激活密码 (unactivePass)
func TryAutoFetchCancelPassword(ctx context.Context, req FetchRequest, logFn func(string)) (*FetchResult, error) {
	baseURL := normalizeBaseURL(req.ServerURL)
	if baseURL == "" {
		return nil, fmt.Errorf("请先填写或从手机读取 UEM 服务器地址")
	}
	if strings.TrimSpace(req.AdminUser) == "" {
		req.AdminUser = "admin"
	}
	if strings.TrimSpace(req.AdminPass) == "" {
		req.AdminPass = "Cncy@1218"
	}
	if strings.TrimSpace(req.TargetAccount) == "" {
		return nil, fmt.Errorf("请先填写或从手机读取当前设备绑定的账号（如 test）")
	}

	tenantID := "mdm"
	loginID := strings.TrimSpace(req.AdminUser)
	if idx := strings.Index(loginID, "@"); idx > 0 && idx < len(loginID)-1 {
		tenantID = loginID[idx+1:]
		loginID = loginID[:idx]
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Timeout: 12 * time.Second,
		Jar:     jar,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	apiBase := baseURL + "/mdm"
	if logFn != nil {
		logFn(fmt.Sprintf("🤖 [尝试自动] 正在连接辰尧 UEM 后台 %s (管理员: %s)...", apiBase, loginID))
	}

	var accessToken string
	var lastLoginStatus int
	var lastLoginErrCode int
	var lastLoginErrMsg string
	var showCaptcha bool

	// 通道 1（优先）：尝试 /mdm/token 直连取 Token（免 RSA 公钥依赖、免图形验证码，跨版本最稳定）
	directForm := url.Values{}
	directForm.Set("loginId", loginID)
	directForm.Set("password", req.AdminPass)
	directForm.Set("tenantId", tenantID)
	tokReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/token", strings.NewReader(directForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	tokReq.Header.Set("Accept", "application/json")
	if tokResp, err := client.Do(tokReq); err == nil {
		tokBytes, _ := io.ReadAll(io.LimitReader(tokResp.Body, 64*1024))
		tokResp.Body.Close()
		var tokData struct {
			AccessToken string `json:"accessToken"`
		}
		_ = json.Unmarshal(tokBytes, &tokData)
		if tokResp.StatusCode == http.StatusOK && tokData.AccessToken != "" {
			accessToken = tokData.AccessToken
			if logFn != nil {
				logFn("✅ [尝试自动] 通过 /mdm/token 直连认证成功！")
			}
		}
	}

	// 通道 2（兜底）：若 /mdm/token 不可用，自动回退到前端 RSA 加盐登录 (/mdm/login)
	if accessToken == "" {
		webToken, err := encryptChenyaoPwd("cncyTech")
		if err != nil {
			return nil, fmt.Errorf("生成 webToken 失败: %w", err)
		}
		infoURL := fmt.Sprintf("%s/settings/personality/loginPageInfo?tenantId=%s&webToken=%s",
			apiBase, url.QueryEscape(tenantID), url.QueryEscape(webToken))
		infoReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, infoURL, nil)
		infoResp, err := client.Do(infoReq)
		if err != nil {
			msg := fmt.Sprintf("无法连接 UEM 服务器 %s: %v", baseURL, err)
			return &FetchResult{Success: false, Message: msg}, fmt.Errorf("%s", msg)
		}
		infoBytes, _ := io.ReadAll(io.LimitReader(infoResp.Body, 32*1024))
		infoResp.Body.Close()

		var pageInfo struct {
			RandomKey string `json:"randomKey"`
			RandomVal string `json:"randomVal"`
		}
		_ = json.Unmarshal(infoBytes, &pageInfo)

		encPwd, err := encryptChenyaoPwd(pageInfo.RandomVal + req.AdminPass)
		if err != nil {
			return nil, fmt.Errorf("RSA 加密密码失败: %w", err)
		}
		form := url.Values{}
		form.Set("loginId", loginID)
		form.Set("password", encPwd)
		form.Set("tenantId", tenantID)
		if pageInfo.RandomKey != "" {
			form.Set("randomKey", pageInfo.RandomKey)
		}

		loginReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/login", strings.NewReader(form.Encode()))
		loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
		loginReq.Header.Set("Accept", "application/json")

		loginResp, err := client.Do(loginReq)
		if err != nil {
			return &FetchResult{Success: false, Message: "登录请求失败: " + err.Error()}, err
		}
		loginBytes, _ := io.ReadAll(io.LimitReader(loginResp.Body, 64*1024))
		loginResp.Body.Close()

		var loginData struct {
			AccessToken string `json:"accessToken"`
			ErrorCode   int    `json:"errorCode"`
			ErrorMsg    string `json:"errorMsg"`
			ShowCaptcha bool   `json:"showCaptcha"`
		}
		_ = json.Unmarshal(loginBytes, &loginData)
		lastLoginStatus = loginResp.StatusCode
		lastLoginErrCode = loginData.ErrorCode
		lastLoginErrMsg = loginData.ErrorMsg
		showCaptcha = loginData.ShowCaptcha || loginData.ErrorCode == 168
		accessToken = loginData.AccessToken
	}

	if showCaptcha && accessToken == "" {
		return &FetchResult{
			Success:     false,
			NeedCaptcha: true,
			Message:     "UEM 后台触发了图形验证码保护（showCaptcha=true），请点击上方「🌐 浏览器打开后台」手动查看取消激活密码。",
		}, nil
	}

	if accessToken == "" {
		return &FetchResult{
			Success: false,
			Message: fmt.Sprintf("UEM 自动登录未成功 (HTTP %d, code=%d, msg=%s)，请检查管理员账号密码或改用浏览器打开后台。",
				lastLoginStatus, lastLoginErrCode, lastLoginErrMsg),
		}, nil
	}

	if logFn != nil {
		logFn(fmt.Sprintf("✅ [尝试自动] UEM 认证就绪，正在检索关联账号 [%s] 的设备列表...", req.TargetAccount))
	}

	// Step 3: 查询设备列表 /mdm/devices
	listURL := fmt.Sprintf("%s/devices?pageNumber=1&pageSize=50&sortOrder=desc&search=%s",
		apiBase, url.QueryEscape(req.TargetAccount))
	listReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	listReq.Header.Set("Authorization", "Bearer "+accessToken)
	listReq.Header.Set("Accept", "application/json")

	listResp, err := client.Do(listReq)
	if err != nil {
		return &FetchResult{Success: false, Message: "查询设备列表失败: " + err.Error()}, err
	}
	listBytes, _ := io.ReadAll(io.LimitReader(listResp.Body, 512*1024))
	listResp.Body.Close()
	listText := string(listBytes)

	// 若未返回数据，回退不带 search 参数拉前 50 台设备再本地过滤
	if !strings.Contains(listText, req.TargetAccount) {
		fallbackReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/devices?pageNumber=1&pageSize=50", nil)
		fallbackReq.Header.Set("Authorization", "Bearer "+accessToken)
		fallbackReq.Header.Set("Accept", "application/json")
		if fbResp, err := client.Do(fallbackReq); err == nil {
			fbBytes, _ := io.ReadAll(io.LimitReader(fbResp.Body, 512*1024))
			fbResp.Body.Close()
			if len(fbBytes) > 0 {
				listBytes = fbBytes
				listText = string(fbBytes)
			}
		}
	}

	// 解析设备列表找到目标账号/序列号的设备 ID（或直接提取 cancelCode）
	deviceID, directPwd := findDeviceIDAndPwd(listBytes, req.TargetAccount, req.DeviceSerial, req.DeviceModel)
	if directPwd != "" {
		if logFn != nil {
			logFn(fmt.Sprintf("🎉 [尝试自动] 直接从设备列表获取到取消激活密码: %s", directPwd))
		}
		return &FetchResult{
			Success:        true,
			CancelPassword: directPwd,
			Message:        "已自动从 UEM 后台获取到取消激活密码！",
		}, nil
	}

	if deviceID == "" {
		return &FetchResult{
			Success: false,
			Message: fmt.Sprintf("已登录 UEM 后台，但未在设备列表中匹配到关联账号 [%s] 的设备，请点浏览器打开后台确认。", req.TargetAccount),
		}, nil
	}

	if logFn != nil {
		logFn(fmt.Sprintf("🔍 [尝试自动] 已定位设备 ID=%s，正在获取详情中的取消激活密码 (cancelCode)...", deviceID))
	}

	// Step 4: 查询设备详情 /mdm/devices/<id> 获取 cancelCode
	detailReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/devices/"+url.PathEscape(deviceID), nil)
	detailReq.Header.Set("Authorization", "Bearer "+accessToken)
	detailReq.Header.Set("Accept", "application/json")

	detailResp, err := client.Do(detailReq)
	if err != nil {
		return &FetchResult{Success: false, Message: "查询设备详情失败: " + err.Error()}, err
	}
	detailBytes, _ := io.ReadAll(io.LimitReader(detailResp.Body, 256*1024))
	detailResp.Body.Close()
	detailText := string(detailBytes)

	pwd := extractJSONStringField(detailText, []string{
		"cancelCode", "unactivePass", "unActivePass", "cancelActivatePwd", "deActivatePwd", "deactivatePwd", "unlockpass", "unlockPwd",
	})
	if pwd != "" {
		if logFn != nil {
			logFn(fmt.Sprintf("🎉 [尝试自动] 成功从 UEM 设备详情获取到取消激活密码 (cancelCode): %s", pwd))
		}
		return &FetchResult{
			Success:        true,
			CancelPassword: pwd,
			Message:        "已自动从 UEM 后台获取到取消激活密码！",
		}, nil
	}

	return &FetchResult{
		Success: false,
		Message: fmt.Sprintf("已获取设备 (ID=%s) 详情，但未找到 cancelCode 字段（返回片段: %s），请点浏览器手动查看。",
			deviceID, truncateStr(detailText, 120)),
	}, nil
}

func findDeviceIDAndPwd(rawJSON []byte, targetAccount, deviceSerial, deviceModel string) (string, string) {
	var parsed any
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		return "", ""
	}
	items := extractMapSlice(parsed)
	targetLower := strings.ToLower(strings.TrimSpace(targetAccount))
	serialLower := strings.ToLower(strings.TrimSpace(deviceSerial))
	modelLower := strings.ToLower(strings.TrimSpace(deviceModel))

	var fallbackID string
	for _, item := range items {
		itemBytes, _ := json.Marshal(item)
		itemStr := strings.ToLower(string(itemBytes))
		id := pickID(item)
		pwd := pickString(item, "cancelCode", "unactivePass", "unActivePass", "cancelActivatePwd")

		// 1. 优先按设备序列号 (serialNum) 100% 精准匹配
		if serialLower != "" && strings.Contains(itemStr, serialLower) && id != "" {
			return id, pwd
		}
		if !strings.Contains(itemStr, targetLower) {
			continue
		}
		if pwd != "" {
			return id, pwd
		}
		if modelLower != "" && strings.Contains(itemStr, modelLower) && id != "" {
			return id, ""
		}
		if fallbackID == "" && id != "" {
			fallbackID = id
		}
	}
	return fallbackID, ""
}

func extractMapSlice(v any) []map[string]any {
	var result []map[string]any
	switch val := v.(type) {
	case []any:
		for _, elem := range val {
			if m, ok := elem.(map[string]any); ok {
				result = append(result, m)
			}
		}
	case map[string]any:
		for _, k := range []string{"rows", "data", "list", "content", "devices", "records", "items"} {
			if sub, exists := val[k]; exists {
				if subSlice := extractMapSlice(sub); len(subSlice) > 0 {
					return subSlice
				}
			}
		}
	}
	return result
}

func pickID(m map[string]any) string {
	for _, k := range []string{"id", "deviceId", "device_id", "udid"} {
		if v, ok := m[k]; ok && v != nil {
			switch tv := v.(type) {
			case string:
				if strings.TrimSpace(tv) != "" {
					return strings.TrimSpace(tv)
				}
			case float64:
				return fmt.Sprintf("%.0f", tv)
			}
		}
	}
	return ""
}

func pickString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func normalizeBaseURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(s), "http://") && !strings.HasPrefix(strings.ToLower(s), "https://") {
		s = "https://" + s
	}
	return strings.TrimRight(s, "/")
}

func extractJSONStringField(jsonText string, keys []string) string {
	for _, k := range keys {
		re := regexp.MustCompile(`(?i)"` + regexp.QuoteMeta(k) + `"\s*:\s*"([^"]+)"`)
		if m := re.FindStringSubmatch(jsonText); len(m) == 2 && strings.TrimSpace(m[1]) != "" {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
