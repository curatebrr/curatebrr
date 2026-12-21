// SPDX-License-Identifier: GPL-2.0-or-later

package redact

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
)

var (
	errorURL           = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)
	errorQuery         = regexp.MustCompile(`[?&]([^=?\s&<>"'#]+)=`)
	errorQueryValue    = regexp.MustCompile(`^(?:"[^"]*"?|'[^']*'?|[^\s&<>"'#]*)`)
	errorAuthorization = regexp.MustCompile(`(?i)\bauthorization["']?\s*[:=]\s*["']?(?:(?:bearer|basic)\s+[^\s,;<>"']+|[^\r\n]*)`)
	errorBearer        = regexp.MustCompile(`(?i)\bbearer\s+[^\s,;<>"']+`)
	errorBasic         = regexp.MustCompile(`(?i)\bbasic\s+([a-z0-9+/]+={0,2})`)
)

// Problem details are untrusted. Retain useful text, but never reflected
// authentication, URL credentials, or query values. Keep only sanitized text
// in Error so every caller, including logs, uses the same safe representation.
func ErrorText(rawURL, credential, text string) string {
	text = errorURL.ReplaceAllStringFunc(text, func(value string) string {
		address, err := url.Parse(value)
		if err != nil {
			return "[redacted]"
		}
		return address.EscapedPath()
	})
	text = errorAuthorization.ReplaceAllString(text, "[redacted]")
	text = errorBearer.ReplaceAllString(text, "[redacted]")
	text = errorBasic.ReplaceAllStringFunc(text, func(value string) string {
		token := errorBasic.FindStringSubmatch(value)[1]
		decoded, err := base64.StdEncoding.DecodeString(token)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(token)
		}
		if err == nil && strings.Contains(string(decoded), ":") {
			return "[redacted]"
		}
		return value
	})
	text = redactQuerySecrets(text)
	secrets := []string{credential}
	if address, err := url.Parse(rawURL); err == nil {
		if address.User != nil {
			password, _ := address.User.Password()
			secrets = append(secrets, address.User.Username(), password)
		}
		secrets = append(secrets, address.RawQuery)
		for _, values := range address.Query() {
			secrets = append(secrets, values...)
		}
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		text = redactEscapedSecret(text, secret)
		for _, value := range []string{url.QueryEscape(secret), url.PathEscape(secret), secret} {
			text = strings.ReplaceAll(text, value, "[redacted]")
		}
	}
	return strings.Join(strings.Fields(text), " ")
}

func redactQuerySecrets(text string) string {
	var result strings.Builder
	cursor := 0
	for _, match := range errorQuery.FindAllStringSubmatchIndex(text, -1) {
		if match[0] < cursor {
			continue
		}
		// Retain parameter names, but redact every value, including encoded
		// spaces and nested query strings such as ?return=/path?token=...
		result.WriteString(text[cursor:match[1]])
		result.WriteString("[redacted]")
		cursor = match[1] + errorQueryValue.FindStringIndex(text[match[1]:])[1]
	}
	result.WriteString(text[cursor:])
	return result.String()
}

// Match mixed literal/percent-encoded secrets in place. Decoding the entire
// detail could split an encoded URL credential at a newly introduced space.
func redactEscapedSecret(text, secret string) string {
	if !strings.Contains(text, "%") {
		return text
	}
	var pattern strings.Builder
	for _, character := range secret {
		literal := string(character)
		pattern.WriteString("(?:" + regexp.QuoteMeta(literal) + "|(?i:")
		encoded := hex.EncodeToString([]byte(literal))
		for i := 0; i < len(encoded); i += 2 {
			pattern.WriteByte('%')
			pattern.WriteString(encoded[i : i+2])
		}
		pattern.WriteString("))")
	}
	redactor, err := regexp.Compile(pattern.String())
	if err != nil {
		return "[redacted]"
	}
	return redactor.ReplaceAllLiteralString(text, "[redacted]")
}
