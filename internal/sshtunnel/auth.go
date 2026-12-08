package sshtunnel

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/crypto/ssh"
)

func authMethods(hop endpoint, home, password string, signers []ssh.Signer) ([]ssh.AuthMethod, error) {
	paths := hop.identities
	useDefaults := len(paths) == 0
	if useDefaults {
		paths = []string{"~/.ssh/id_ed25519", "~/.ssh/id_ecdsa", "~/.ssh/id_rsa"}
	}
	for _, path := range paths {
		path = expandHome(path, home)
		key, err := os.ReadFile(path)
		if useDefaults && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取 SSH 私钥 %s：%w", path, err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		var encrypted *ssh.PassphraseMissingError
		if errors.As(err, &encrypted) {
			if password == "" {
				continue
			}
			signer, err = ssh.ParsePrivateKeyWithPassphrase(key, []byte(password))
		}
		if err != nil {
			return nil, fmt.Errorf("解析 SSH 私钥 %s：%w", path, err)
		}
		signers = append(signers, signer)
	}
	var methods []ssh.AuthMethod
	if len(signers) != 0 {
		methods = append(methods, ssh.PublicKeys(signers...))
	}
	if password != "" {
		methods = append(methods, ssh.Password(password), ssh.KeyboardInteractive(
			func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = password
				}
				return answers, nil
			},
		))
	}
	return methods, nil
}
