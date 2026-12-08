package middleware

import (
	"net"

	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/utils"
)

// UseClientIP makes ClientIP of the admin router follow utils.ExtractClientIP,
// the one rule the phishing server reads the client IP by. A forwarding
// header is read only when the connection comes from a trusted proxy, so a
// client that connects directly can not pick its own IP by sending the
// header. With no trusted proxies no header is read.
//
// The router itself reads no header. The middleware puts the client IP in
// place of the address of the connection, and the router returns that.
func UseClientIP(router *gin.Engine, trust utils.IPTrust) error {
	if err := router.SetTrustedProxies(nil); err != nil {
		return err
	}
	// a trusted platform header would be read from any connection
	router.TrustedPlatform = ""
	router.Use(func(c *gin.Context) {
		ip := utils.ExtractClientIP(c.Request, trust)
		_, port, err := net.SplitHostPort(c.Request.RemoteAddr)
		if err != nil {
			port = "0"
		}
		c.Request.RemoteAddr = net.JoinHostPort(ip, port)
		c.Next()
	})
	return nil
}

// UsePortalClientIP makes ClientIP of the portal router return the IP the
// host dispatch matched the network filters on, so the filters, the session
// binding, the rate limits and the logs all use one address. A request
// without it gets utils.StrictClientIP, the rule the dispatch reads it by.
// The router itself reads no header.
func UsePortalClientIP(router *gin.Engine, trust utils.IPTrust) error {
	if err := router.SetTrustedProxies(nil); err != nil {
		return err
	}
	router.TrustedPlatform = ""
	router.Use(func(c *gin.Context) {
		ip, ok := service.PortalVisitorIP(c.Request.Context())
		if !ok || ip == "" {
			ip = utils.StrictClientIP(c.Request, trust)
		}
		_, port, err := net.SplitHostPort(c.Request.RemoteAddr)
		if err != nil {
			port = "0"
		}
		c.Request.RemoteAddr = net.JoinHostPort(ip, port)
		c.Next()
	})
	return nil
}

// ConfigureClientIP sets how the phishing router finds the client IP for the
// few places that ask the router. A forwarding header is read only when the
// connection comes from one of proxies, and none is read with no proxies.
// When header is set it is the only header that is read. The address of the
// connection is left as it is, the TLS fingerprint is looked up by it.
func ConfigureClientIP(router *gin.Engine, proxies []string, header string) error {
	if len(proxies) == 0 {
		proxies = nil
	}
	if err := router.SetTrustedProxies(proxies); err != nil {
		return err
	}
	router.TrustedPlatform = ""
	router.ForwardedByClientIP = true
	if header != "" {
		router.RemoteIPHeaders = []string{header}
	}
	return nil
}
