package asr

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xa

	wsMaxPayload = 4 << 20 // 4 MiB guard
	wsGUID       = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

type wsConn struct {
	raw net.Conn
	br  *bufio.Reader

	wmu       sync.Mutex
	closed    bool
	closeSent bool
}

func dialWS(ctx context.Context, rawURL string, headers http.Header) (*wsConn, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("无效的 WebSocket 地址: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http":
		scheme = "ws"
	case "https":
		scheme = "wss"
	case "ws", "wss":
	default:
		return nil, fmt.Errorf("不支持的协议 %q（需要 ws:// 或 wss://）", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("WebSocket 地址缺少主机名")
	}

	hostPort := u.Host
	if u.Port() == "" {
		defaultPort := "80"
		if scheme == "wss" {
			defaultPort = "443"
		}
		hostPort = net.JoinHostPort(u.Hostname(), defaultPort)
	}

	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	if scheme == "wss" {
		td := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: u.Hostname()},
		}
		conn, err = td.DialContext(ctx, "tcp", hostPort)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", hostPort)
	}
	if err != nil {
		return nil, fmt.Errorf("无法连接 WebSocket 服务: %w", err)
	}

	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, err
	}

	var keyRaw [16]byte
	if _, err := rand.Read(keyRaw[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyRaw[:])

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	var req strings.Builder
	req.WriteString("GET ")
	req.WriteString(reqURI)
	req.WriteString(" HTTP/1.1\r\n")
	req.WriteString("Host: ")
	req.WriteString(u.Host)
	req.WriteString("\r\n")
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	req.WriteString("Sec-WebSocket-Key: ")
	req.WriteString(secKey)
	req.WriteString("\r\n")
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, vals := range headers {
		ck := http.CanonicalHeaderKey(k)
		switch ck {
		case "Host", "Upgrade", "Connection", "Sec-Websocket-Key", "Sec-Websocket-Version":
			continue
		}
		for _, v := range vals {
			req.WriteString(ck)
			req.WriteString(": ")
			req.WriteString(v)
			req.WriteString("\r\n")
		}
	}
	req.WriteString("\r\n")

	if _, err := io.WriteString(conn, req.String()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("发送 WebSocket 握手失败: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("读取 WebSocket 握手响应失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = conn.Close()
		if len(snippet) > 0 {
			return nil, fmt.Errorf("WebSocket 握手失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
		}
		return nil, fmt.Errorf("WebSocket 握手失败 (HTTP %d %s)", resp.StatusCode, resp.Status)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		_ = conn.Close()
		return nil, errors.New("WebSocket 握手失败：响应缺少 Upgrade: websocket")
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != computeWSAccept(secKey) {
		_ = conn.Close()
		return nil, errors.New("WebSocket 握手失败：Sec-WebSocket-Accept 校验不通过")
	}

	_ = conn.SetDeadline(time.Time{})
	return &wsConn{raw: conn, br: br}, nil
}

func computeWSAccept(secKey string) string {
	h := sha1.Sum([]byte(secKey + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func (c *wsConn) WriteText(data []byte) error {
	return c.writeFrame(wsOpText, data)
}

func (c *wsConn) WriteBinary(data []byte) error {
	return c.writeFrame(wsOpBinary, data)
}

func (c *wsConn) WritePing(data []byte) error {
	if len(data) > 125 {
		data = data[:125]
	}
	return c.writeFrame(wsOpPing, data)
}

func (c *wsConn) WritePong(data []byte) error {
	if len(data) > 125 {
		data = data[:125]
	}
	return c.writeFrame(wsOpPong, data)
}

func (c *wsConn) WriteClose(code uint16, reason string) error {
	c.wmu.Lock()
	if c.closed || c.closeSent {
		c.wmu.Unlock()
		return nil
	}
	c.closeSent = true
	c.wmu.Unlock()

	if len(reason) > 123 {
		reason = reason[:123]
	}
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload[:2], code)
	copy(payload[2:], reason)
	return c.writeFrame(wsOpClose, payload)
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()

	if c.closed {
		return ErrStreamClosed
	}

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	hdrLen := 2
	switch {
	case n <= 125:
		hdr[1] = 0x80 | byte(n)
	case n <= 65535:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}

	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	copy(hdr[hdrLen:hdrLen+4], mask[:])
	hdrLen += 4

	frame := make([]byte, hdrLen+n)
	copy(frame[:hdrLen], hdr[:hdrLen])
	for i := range n {
		frame[hdrLen+i] = payload[i] ^ mask[i&3]
	}

	_ = c.raw.SetWriteDeadline(time.Now().Add(10 * time.Second))
	for written := 0; written < len(frame); {
		k, err := c.raw.Write(frame[written:])
		written += k
		if err != nil {
			return err
		}
	}
	_ = c.raw.SetWriteDeadline(time.Time{})
	return nil
}

func (c *wsConn) ReadMessage(ctx context.Context) (byte, []byte, error) {
	stop := context.AfterFunc(ctx, func() {
		_ = c.raw.SetReadDeadline(time.Now())
	})
	defer func() {
		stop()
		_ = c.raw.SetReadDeadline(time.Time{})
	}()

	var (
		msgOp  byte
		buffer []byte
	)

	for {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}

		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return 0, nil, err
		}
		fin := hdr[0]&0x80 != 0
		op := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		plen := uint64(hdr[1] & 0x7f)

		switch plen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			plen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			plen = binary.BigEndian.Uint64(ext[:])
		}

		if plen > wsMaxPayload {
			return 0, nil, fmt.Errorf("WebSocket 消息过大 (%d bytes)", plen)
		}

		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}

		payload := make([]byte, int(plen))
		if plen > 0 {
			if _, err := io.ReadFull(c.br, payload); err != nil {
				return 0, nil, err
			}
			if masked {
				for i := range payload {
					payload[i] ^= mask[i&3]
				}
			}
		}

		switch op {
		case wsOpClose:
			_ = c.WriteClose(1000, "")
			return wsOpClose, nil, io.EOF
		case wsOpPing:
			_ = c.WritePong(payload)
			continue
		case wsOpPong:
			continue
		case wsOpText, wsOpBinary:
			msgOp = op
			buffer = payload
			if fin {
				return msgOp, buffer, nil
			}
		case wsOpContinuation:
			if msgOp == 0 {
				return 0, nil, errors.New("WebSocket 协议错误：意外的分片延续帧")
			}
			if len(buffer)+len(payload) > wsMaxPayload {
				return 0, nil, errors.New("WebSocket 分片消息过大")
			}
			buffer = append(buffer, payload...)
			if fin {
				return msgOp, buffer, nil
			}
		default:
			return 0, nil, fmt.Errorf("WebSocket 不支持的操作码 0x%x", op)
		}
	}
}

func (c *wsConn) Close() error {
	c.wmu.Lock()
	if c.closed {
		c.wmu.Unlock()
		return nil
	}
	c.closed = true
	c.wmu.Unlock()
	return c.raw.Close()
}
