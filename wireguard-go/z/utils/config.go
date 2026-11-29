package utils

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"

	"golang.zx2c4.com/wireguard/z/models"
)

type WireGuardConfigGenerator struct{}

func base64ToHex(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (g *WireGuardConfigGenerator) Generate(
	peer models.WireGuardPeer,
	dns string,
	allowedIPs string,
	persistentKeepalive int,
) string {
	return g.GenerateWithPresharedKey(peer, dns, allowedIPs, persistentKeepalive, "")
}

func (g *WireGuardConfigGenerator) GenerateWithPresharedKey(
	peer models.WireGuardPeer,
	dns string,
	allowedIPs string,
	persistentKeepalive int,
	presharedKey string,
) string {
	if persistentKeepalive == 0 {
		persistentKeepalive = 15
	}
	return g.GenerateWithPresharedKeyAndKeepalive(
		peer, dns, allowedIPs, persistentKeepalive, presharedKey,
	)
}

func (g *WireGuardConfigGenerator) GenerateWithPresharedKeyAndKeepalive(
	peer models.WireGuardPeer,
	dns string,
	allowedIPs string,
	persistentKeepalive int,
	presharedKey string,
) string {
	return g.generate(peer, dns, allowedIPs, persistentKeepalive, presharedKey, true)
}

func (g *WireGuardConfigGenerator) GeneratePeerUpdateWithPresharedKey(
	peer models.WireGuardPeer,
	dns string,
	allowedIPs string,
	persistentKeepalive int,
	presharedKey string,
) string {
	return g.generate(peer, dns, allowedIPs, persistentKeepalive, presharedKey, false)
}

func (g *WireGuardConfigGenerator) generate(
	peer models.WireGuardPeer,
	dns string,
	allowedIPs string,
	persistentKeepalive int,
	presharedKey string,
	replacePeers bool,
) string {
	if allowedIPs == "" {
		allowedIPs = "0.0.0.0/0"
	}

	var sb strings.Builder

	// sb.WriteString("[Interface]\n")
	// sb.WriteString(fmt.Sprintf("PrivateKey = %s\n", peer.MyPrivateKey))
	// sb.WriteString(fmt.Sprintf("Address = %s\n", peer.MyAddress))

	// if dns != "" {
	// 	sb.WriteString(fmt.Sprintf("DNS = %s\n", dns))
	// }

	// sb.WriteString("\n")

	// sb.WriteString("[Peer]\n")
	// sb.WriteString(fmt.Sprintf("PublicKey = %s\n", peer.PeerPublicKey))
	// sb.WriteString(fmt.Sprintf("Endpoint = %s:%d\n", peer.EndpointIP, peer.EndpointPort))
	// sb.WriteString(fmt.Sprintf("AllowedIPs = %s\n", allowedIPs))
	// sb.WriteString(fmt.Sprintf("PersistentKeepalive = %d\n", persistentKeepalive))

	priv, err := base64ToHex(peer.MyPrivateKey)
	if err != nil {
		return ""
	}

	pub, err := base64ToHex(peer.PeerPublicKey)
	if err != nil {
		return ""
	}

	sb.WriteString(fmt.Sprintf("private_key=%s\n", priv))
	if replacePeers {
		sb.WriteString("replace_peers=true\n")
	}

	sb.WriteString(fmt.Sprintf("public_key=%s\n", pub))
	if presharedKey != "" {
		sb.WriteString(fmt.Sprintf("preshared_key=%s\n", presharedKey))
	}
	sb.WriteString(fmt.Sprintf("endpoint=%s:%d\n", peer.EndpointIP, peer.EndpointPort))
	sb.WriteString("replace_allowed_ips=true\n")
	for _, allowedIP := range strings.Split(allowedIPs, ",") {
		allowedIP = strings.TrimSpace(allowedIP)
		if allowedIP != "" {
			sb.WriteString(fmt.Sprintf("allowed_ip=%s\n", allowedIP))
		}
	}
	sb.WriteString(fmt.Sprintf("persistent_keepalive_interval=%d\n", persistentKeepalive))
	return sb.String()
}

func derivePresharedKey(pair, secret string) string {
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("orbitx/wireguard/psk/" + pair + "/" + secret))
	return hex.EncodeToString(sum[:])
}
