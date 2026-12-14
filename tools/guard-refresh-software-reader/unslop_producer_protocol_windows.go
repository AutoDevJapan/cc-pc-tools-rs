//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"sync/atomic"
)

const (
	askProducerDomain      = "godd-unslop-held-producer-v1"
	askProducerReadyLimit  = 64 << 10
	askProducerFinalLimit  = 16 << 10
	askProducerOutputLimit = 80 << 10
)

type askProducerExpected struct {
	Nonce, Source, InputManifestSHA string
}

type askProducerReady struct {
	Domain           string                `json:"domain"`
	Phase            string                `json:"phase"`
	Nonce            string                `json:"nonce"`
	Source           string                `json:"source"`
	InputManifestSHA string                `json:"input_manifest_sha256"`
	ArtifactSHA      string                `json:"artifact_sha256"`
	ArtifactBytes    int                   `json:"artifact_bytes"`
	ArtifactIdentity softwareIdentity      `json:"artifact_identity"`
	EvidenceSHA      string                `json:"evidence_sha256"`
	EvidenceBytes    int                   `json:"evidence_bytes"`
	EvidenceIdentity softwareIdentity      `json:"evidence_identity"`
	CompilerProcess  unslopProcessIdentity `json:"compiler_process"`
}

type askProducerACK struct {
	Domain           string           `json:"domain"`
	Nonce            string           `json:"nonce"`
	Source           string           `json:"source"`
	InputManifestSHA string           `json:"input_manifest_sha256"`
	ArtifactSHA      string           `json:"artifact_sha256"`
	ArtifactIdentity softwareIdentity `json:"artifact_identity"`
	EvidenceSHA      string           `json:"evidence_sha256"`
}

type askProducerFinal struct {
	Ready       askProducerReady `json:"ready"`
	Phase       string           `json:"phase"`
	ACKReceived bool             `json:"ack_received"`
}

var errAskProducerExchange = errors.New("producer_handshake_unconfirmed")

func (expected askProducerExpected) valid() bool {
	return unslopHex(expected.Nonce, 32) && unslopHex(expected.Source, 40) &&
		unslopHex(expected.InputManifestSHA, 64)
}

func (r askProducerReady) matches(expected askProducerExpected) bool {
	return r.Domain == askProducerDomain && r.Phase == "ready" &&
		r.Nonce == expected.Nonce && r.Source == expected.Source && r.InputManifestSHA == expected.InputManifestSHA &&
		unslopHex(r.ArtifactSHA, 64) && r.ArtifactBytes > 0 && r.ArtifactBytes <= 32<<20 && askProducerFileIdentity(r.ArtifactIdentity) &&
		unslopHex(r.EvidenceSHA, 64) && r.EvidenceBytes > 0 && r.EvidenceBytes <= 8<<20 && askProducerFileIdentity(r.EvidenceIdentity) &&
		r.CompilerProcess.PID != 0 && r.CompilerProcess.Created != 0
}

func askProducerFileIdentity(id softwareIdentity) bool {
	for _, value := range []string{id.Volume, id.FileID, id.Created} {
		number, err := strconv.ParseUint(value, 10, 64)
		if err != nil || strconv.FormatUint(number, 10) != value {
			return false
		}
	}
	return true
}

func askProducerFrame(raw []byte, limit int, value any) bool {
	if len(raw) == 0 || len(raw) > limit || dsRunnerUniqueKeys(raw) != nil {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value) == nil
}

type askProducerExchange struct {
	ctx           context.Context
	cancel        context.CancelFunc
	expected      askProducerExpected
	hold          func(context.Context, askNativeProcess, askProducerReady) bool
	ready         chan []byte
	root          askNativeProcess
	phase         atomic.Uint32
	seen          askProducerReady
	finalReceived bool
}

const (
	askProducerAwaitingACK uint32 = iota
	askProducerWritingACK
	askProducerEarlyOutput
)

// Stdout can report the final frame while Write is returning. It cannot
// advance the exchange unless that exact write and the owned Close succeed.
func (p *askProducerExchange) observeTail() {
	p.phase.CompareAndSwap(askProducerAwaitingACK, askProducerEarlyOutput)
}

func (p *askProducerExchange) WriteTo(writer io.Writer) (int64, error) {
	var raw []byte
	select {
	case raw = <-p.ready:
		defer clear(raw)
	case <-p.ctx.Done():
		return 0, p.ctx.Err()
	}
	var ready askProducerReady
	if !askProducerFrame(raw, askProducerReadyLimit, &ready) || !ready.matches(p.expected) {
		return 0, errAskProducerExchange
	}
	if p.ctx.Err() != nil || p.phase.Load() != askProducerAwaitingACK ||
		p.root.PID == 0 || p.root.Creation == 0 || !p.hold(p.ctx, p.root, ready) {
		return 0, errAskProducerExchange
	}
	ack := askProducerACK{
		Domain: ready.Domain, Nonce: ready.Nonce, Source: ready.Source,
		InputManifestSHA: ready.InputManifestSHA, ArtifactSHA: ready.ArtifactSHA,
		ArtifactIdentity: ready.ArtifactIdentity, EvidenceSHA: ready.EvidenceSHA,
	}
	line, err := json.Marshal(ack)
	if err != nil || len(line) >= 4096 {
		return 0, errAskProducerExchange
	}
	line = append(line, '\n')
	defer clear(line)
	if !p.phase.CompareAndSwap(askProducerAwaitingACK, askProducerWritingACK) || p.ctx.Err() != nil {
		return 0, errAskProducerExchange
	}
	n, err := writer.Write(line)
	if err != nil || n != len(line) {
		return int64(n), errAskProducerExchange
	}
	// The pipe owner publishes CopyFinished after WriteTo returns.
	p.seen = ready
	return int64(n), nil
}

func (p *askProducerExchange) Close() error {
	p.cancel()
	return nil
}

func (p *askProducerExchange) finalMatches(output []byte) bool {
	frame, rest, newline := bytes.Cut(output, []byte{'\n'})
	var final askProducerFinal
	return newline && len(rest) == 0 && askProducerFrame(frame, askProducerFinalLimit, &final) &&
		final.Phase == "ack_received" && final.ACKReceived && final.Ready == p.seen
}

type askProducerWorkerResult struct {
	unslopProducerCompletion
	root askNativeProcess
}

// The fixed capture owner supplies the admitted worker arguments and retains
// the inputs and artifact. Its hold callback must finish or honor cancellation.
func askOwnedUnslopProducer(ctx context.Context, args []string, expected askProducerExpected,
	hold func(context.Context, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error) {
	if err := ctx.Err(); err != nil {
		return askProducerWorkerResult{}, err
	}
	_, bounded := ctx.Deadline()
	if !bounded || !expected.valid() || hold == nil {
		return askProducerWorkerResult{}, errAskProducerExchange
	}
	self, err := os.Executable()
	if err != nil {
		return askProducerWorkerResult{}, errAskProducerExchange
	}
	exchangeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	exchange := &askProducerExchange{
		ctx: exchangeCtx, cancel: cancel, expected: expected,
		hold: hold, ready: make(chan []byte, 1),
	}
	child := askRunOwnedChild(ctx, self, nil, exchange, args...)
	completion := askProducerWorkerResult{
		unslopProducerCompletion: unslopProducerCompletion{Child: child},
		root:                     exchange.root,
	}
	if err := ctx.Err(); err != nil {
		return completion, err
	}
	if !exchange.finalReceived || !askStrictJobResultComplete(child, exchange.root) {
		return completion, errAskProducerExchange
	}
	completion.ACKReceived = true
	return completion, nil
}
