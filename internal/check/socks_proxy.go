package check

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// ParseSOCKSProxy accepts an empty setting or a SOCKS5 URL with optional credentials.
func ParseSOCKSProxy(value string) (*url.URL, error) {
	if value == "" {
		return nil, nil
	}
	if len(value) > 2048 {
		return nil, errors.New("keep the proxy URL to 2048 characters")
	}
	proxy, err := url.Parse(value)
	if err != nil || (proxy.Scheme != "socks5" && proxy.Scheme != "socks5h") || proxy.Hostname() == "" {
		return nil, errors.New("use a socks5:// or socks5h:// URL with a host")
	}
	if proxy.ForceQuery || proxy.RawQuery != "" || strings.Contains(value, "#") ||
		(proxy.Path != "" && proxy.Path != "/") {
		return nil, errors.New("the proxy URL can only contain credentials, a host and a port")
	}
	if port := proxy.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65_535 {
			return nil, errors.New("the proxy port must be from 1 to 65535")
		}
	}
	if proxy.User != nil {
		username := proxy.User.Username()
		password, _ := proxy.User.Password()
		if len(username) == 0 || len(username) > 255 || len(password) > 255 {
			return nil, errors.New("use a proxy username and credentials of at most 255 bytes each")
		}
	}
	return proxy, nil
}
