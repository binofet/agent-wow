package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1" // The 3.3.5a SRP6 protocol uses SHA-1.
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"slices"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const clientBuild = 12340

var (
	srpModulus, _ = new(big.Int).SetString("894B645E89E1535BBDAD5B8B290650530801B18EBFBF5E8FAB3C82872A3E9BB7", 16)
	srpGenerator  = big.NewInt(7)
)

func (s *playbackServer) serveLogin(_ context.Context, conn net.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		return err
	}
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return err
	}
	isReconnect := header[0] == opcode.AuthReconnectChallenge
	if header[0] != opcode.AuthLogonChallenge && !isReconnect {
		return errors.New("unexpected login request")
	}
	if header[1] != 8 || binary.LittleEndian.Uint16(header[2:]) != 30+uint16(len(observerAccount)) {
		return errors.New("unexpected login protocol or account length")
	}
	body := make([]byte, 30+len(observerAccount))
	if _, err := io.ReadFull(conn, body); err != nil {
		return err
	}
	if !bytes.Equal(body[:7], []byte{'W', 'o', 'W', 0, 3, 3, 5}) ||
		binary.LittleEndian.Uint16(body[7:]) != clientBuild ||
		body[29] != byte(len(observerAccount)) || string(body[30:]) != observerAccount {
		return errors.New("only the synthetic observer and build 12340 are accepted")
	}
	if isReconnect {
		if err := s.reconnect(conn); err != nil {
			return err
		}
	} else {
		key, err := authenticateObserver(conn, s.password)
		if err != nil {
			return err
		}
		s.setKey(key)
	}
	for {
		var req [5]byte
		if _, err := io.ReadFull(conn, req[:]); err != nil {
			return err
		}
		if req[0] != opcode.AuthRealmList {
			return errors.New("unexpected realm list request")
		}
		if err := writeFull(conn, localRealmList(s.worldAddress, s.realmName)); err != nil {
			return err
		}
	}
}

func authenticateObserver(conn net.Conn, password string) ([40]byte, error) {
	var salt [32]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return [40]byte{}, err
	}
	private, err := rand.Int(rand.Reader, new(big.Int).Sub(srpModulus, big.NewInt(1)))
	if err != nil {
		return [40]byte{}, err
	}
	private.Add(private, big.NewInt(1))
	identity := sha1.Sum([]byte(observerAccount + ":" + password))
	verifier := new(big.Int).Exp(srpGenerator, fromLittle(hashParts(salt[:], identity[:])), srpModulus)
	public := new(big.Int).Exp(srpGenerator, private, srpModulus)
	public.Add(public, new(big.Int).Mul(big.NewInt(3), verifier)).Mod(public, srpModulus)
	pub, modulus := toLittle(public), toLittle(srpModulus)
	reply := append([]byte{opcode.AuthLogonChallenge, 0, 0}, pub...)
	reply = append(reply, 1, 7, 32)
	reply = append(reply, modulus...)
	reply = append(reply, salt[:]...)
	reply = append(reply, make([]byte, 17)...)
	if err := writeFull(conn, reply); err != nil {
		return [40]byte{}, err
	}
	var proof [75]byte
	if _, err := io.ReadFull(conn, proof[:]); err != nil {
		return [40]byte{}, err
	}
	clientPublic := fromLittle(proof[1:33])
	if proof[0] != opcode.AuthLogonProof || proof[73] != 0 || proof[74] != 0 ||
		clientPublic.Sign() <= 0 || clientPublic.Cmp(srpModulus) >= 0 {
		return [40]byte{}, errors.New("invalid observer SRP proof")
	}
	scrambler := fromLittle(hashParts(proof[1:33], pub))
	shared := new(big.Int).Exp(verifier, scrambler, srpModulus)
	shared.Mul(shared, clientPublic).Mod(shared, srpModulus)
	shared.Exp(shared, private, srpModulus)
	key := interleaveKey(toLittle(shared))
	groupHash, generatorHash := sha1.Sum(modulus), sha1.Sum([]byte{7})
	for i := range groupHash {
		groupHash[i] ^= generatorHash[i]
	}
	userHash := sha1.Sum([]byte(observerAccount))
	expected := hashParts(groupHash[:], userHash[:], salt[:], proof[1:33], pub, key[:])
	if subtle.ConstantTimeCompare(proof[33:53], expected) != 1 {
		_ = writeFull(conn, []byte{opcode.AuthLogonProof, 0x05})
		return [40]byte{}, errors.New("incorrect one-run observer password")
	}
	serverProof := hashParts(proof[1:33], expected, key[:])
	reply = append([]byte{opcode.AuthLogonProof, 0}, serverProof...)
	reply = append(reply, make([]byte, 10)...)
	return key, writeFull(conn, reply)
}

func (s *playbackServer) reconnect(conn net.Conn) error {
	key, ok := s.currentKey()
	if !ok {
		_ = writeFull(conn, []byte{opcode.AuthReconnectChallenge, 0x04})
		return errors.New("observer must log in before reconnecting")
	}
	var challenge [16]byte
	if _, err := rand.Read(challenge[:]); err != nil {
		return err
	}
	reply := append([]byte{opcode.AuthReconnectChallenge, 0}, challenge[:]...)
	reply = append(reply, make([]byte, 16)...)
	if err := writeFull(conn, reply); err != nil {
		return err
	}
	var proof [58]byte
	if _, err := io.ReadFull(conn, proof[:]); err != nil {
		return err
	}
	expected := hashParts([]byte(observerAccount), proof[1:17], challenge[:], key[:])
	if proof[0] != opcode.AuthReconnectProof || subtle.ConstantTimeCompare(proof[17:37], expected) != 1 {
		_ = writeFull(conn, []byte{opcode.AuthReconnectProof, 0x04})
		return errors.New("invalid observer reconnect proof")
	}
	return writeFull(conn, []byte{opcode.AuthReconnectProof, 0, 0, 0})
}

func localRealmList(address, name string) []byte {
	body := []byte{0, 0, 0, 0, 1, 0, 0, 0, 0}
	if name == "" {
		name = "Buddy Playback"
	}
	body = append(body, name...)
	body = append(body, 0)
	body = append(body, address...)
	body = append(body, 0)
	body = append(body, 0, 0, 0, 0, 1, 1, 1, 0x10, 0)
	packet := binary.LittleEndian.AppendUint16([]byte{opcode.AuthRealmList}, uint16(len(body)))
	return append(packet, body...)
}

func hashParts(parts ...[]byte) []byte {
	h := sha1.New()
	for _, part := range parts {
		_, _ = h.Write(part)
	}
	return h.Sum(nil)
}

func fromLittle(bytes []byte) *big.Int {
	value := slices.Clone(bytes)
	slices.Reverse(value)
	return new(big.Int).SetBytes(value)
}

func toLittle(value *big.Int) []byte {
	result := value.FillBytes(make([]byte, 32))
	slices.Reverse(result)
	return result
}

func interleaveKey(shared []byte) [40]byte {
	start := 0
	for start < len(shared) && shared[start] == 0 {
		start++
	}
	start += start % 2
	var even, odd []byte
	for i := start; i < len(shared); i += 2 {
		even = append(even, shared[i])
		odd = append(odd, shared[i+1])
	}
	evenDigest := sha1.Sum(even)
	oddDigest := sha1.Sum(odd)
	var key [40]byte
	for i := range evenDigest {
		key[2*i], key[2*i+1] = evenDigest[i], oddDigest[i]
	}
	return key
}

func writeFull(writer io.Writer, payload []byte) error {
	_, err := io.Copy(writer, bytes.NewReader(payload))
	return err
}
