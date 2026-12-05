package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// エージェントの TLS とペアリング (denpa の docs/agent.md「denpa とは TLS で組む」の決まりに沿う)。
//
// - エージェントは自分の鍵 (EC P-256) と自己署名の証明書を持ち、作り直さない
// - 相手の見分けは証明書の指紋 (DER の SHA-256、小文字 hex) で行う
// - 組むときは合言葉から作る proof を確かめ合う:
//   proof = base64url(HMAC-SHA256(合言葉(文字列), "denpa-pair/<role>\n" + A + "\n" + D))
// - 組んだ相手の指紋は tls/clients に 1 行 1 つで持つ

type tlsState struct {
	dir     string
	cert    tls.Certificate
	certDER []byte
	ownFP   string // A
	token   string
	clients map[string]bool
}

func fingerprintOfDER(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func proofFor(token, role, agentFP, clientFP string) string {
	mac := hmacSHA256([]byte(token), []byte("denpa-pair/"+role+"\n"+agentFP+"\n"+clientFP))
	return base64.RawURLEncoding.EncodeToString(mac)
}

func hmacSHA256(key, msg []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(msg)
	return h.Sum(nil)
}

// loadTLS は tls/ の鍵・証明書・合言葉・組んだ相手を読み、無ければ作る。
func loadTLS(dir string, envToken string) (*tlsState, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dir, "agent.key")
	crtPath := filepath.Join(dir, "agent.crt")

	keyPEM, err := os.ReadFile(keyPath)
	if os.IsNotExist(err) {
		keyPEM, err = generateKeyAndCert(keyPath, crtPath)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	crtPEM, err := os.ReadFile(crtPath)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(crtPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("鍵と証明書を読めません: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	cert.Leaf = leaf

	st := &tlsState{dir: dir, cert: cert, certDER: cert.Certificate[0], clients: map[string]bool{}}
	st.ownFP = fingerprintOfDER(st.certDER)

	// 合言葉: 環境変数が空でなければそちら。無ければファイル (無ければ作る)
	if envToken != "" {
		st.token = envToken
	} else {
		tokenPath := filepath.Join(dir, "pair-token")
		b, err := os.ReadFile(tokenPath)
		if os.IsNotExist(err) {
			raw := make([]byte, 32)
			if _, err := rand.Read(raw); err != nil {
				return nil, err
			}
			st.token = base64.RawURLEncoding.EncodeToString(raw)
			if err := writeFile0600(tokenPath, []byte(st.token)); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			st.token = strings.TrimSpace(string(b))
		}
	}

	// 組んだ相手
	clientsPath := filepath.Join(dir, "clients")
	if b, err := os.ReadFile(clientsPath); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				st.clients[line] = true
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return st, nil
}

func generateKeyAndCert(keyPath, crtPath string) ([]byte, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "denpa-nasne-agent"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(100, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost", host},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, publicKey(priv), priv)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	crtPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := writeFile0600(keyPath, keyPEM); err != nil {
		return nil, err
	}
	if err := writeFile0600(crtPath, crtPEM); err != nil {
		return nil, err
	}
	return keyPEM, nil
}

func publicKey(priv crypto.PrivateKey) crypto.PublicKey {
	if k, ok := priv.(*ecdsa.PrivateKey); ok {
		return &k.PublicKey
	}
	return nil
}

func writeFile0600(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

func (st *tlsState) isPaired(fp string) bool {
	if fp == "" {
		return false
	}
	if fp == st.ownFP {
		return true // 自分の証明書で来た相手 (--status) は通す
	}
	return st.clients[fp]
}

func (st *tlsState) addClient(fp string) error {
	st.clients[fp] = true
	return st.saveClients()
}

func (st *tlsState) removeClient(fp string) error {
	delete(st.clients, fp)
	return st.saveClients()
}

func (st *tlsState) saveClients() error {
	var lines []string
	for fp := range st.clients {
		lines = append(lines, fp)
	}
	return writeFile0600(filepath.Join(st.dir, "clients"), []byte(strings.Join(lines, "\n")+"\n"))
}

func (st *tlsState) pairedCount() int { return len(st.clients) }

// checkProof は denpa が出した proof を確かめる。
func (st *tlsState) checkProof(got, clientFP string) bool {
	want := proofFor(st.token, "client", st.ownFP, clientFP)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (st *tlsState) agentProof(clientFP string) string {
	return proofFor(st.token, "agent", st.ownFP, clientFP)
}

// peerFingerprint は接続のクライアント証明書の指紋。無ければ ""。
func peerFingerprint(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	return fingerprintOfDER(r.TLS.PeerCertificates[0].Raw)
}
