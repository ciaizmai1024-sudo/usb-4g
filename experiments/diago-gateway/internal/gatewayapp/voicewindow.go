package gatewayapp

import (
	"context"
	"errors"
	"sync"
	"time"

	gateway "example.com/usb4g/diago-gateway"
	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
)

var errVoiceWindowClosed = errors.New("voice window closed")

// voiceFence is the durable recovery interlock (internal/mediafence).
type voiceFence interface {
	gateway.MediaInterlock
	ClearAfterProof(context.Context, func(context.Context) error) error
	Close() error
}

// diagnosticOpener claims Interface 4 for one call lease on the current USB
// enumeration. It is installed by the Linux transport supervisor only.
type diagnosticOpener func(valid func() bool) (voice.DiagnosticTransport, error)

// voiceWindow holds the state of the time-boxed hardware voice acceptance
// window. A zero value is inert: no configuration enables it.
type voiceWindow struct {
	mu            sync.Mutex
	fence         voiceFence
	opener        diagnosticOpener
	answers       int
	proofTriedGen string
	guard         gateway.MediaGuard
}

func (r *gatewayRuntime) windowOpen() bool {
	w := r.cfg.VoiceWindow
	return w.Enabled && time.Now().Unix() < w.NotAfter
}

func (r *gatewayRuntime) hardwareVoiceConfigured() bool {
	return r.cfg.VoiceService.Enabled || r.cfg.VoiceWindow.Enabled
}

func (r *gatewayRuntime) hardwareVoiceEnabled() bool {
	return r.cfg.VoiceService.Enabled || r.windowOpen()
}

func (r *gatewayRuntime) voiceFenceDir() string {
	if r.cfg.VoiceService.Enabled {
		return r.cfg.VoiceService.FenceDir
	}
	return r.cfg.VoiceWindow.FenceDir
}

// takeIncomingAnswer spends one of the configured answers. Outside a voice
// window it is a no-op so existing modes are unchanged.
func (r *gatewayRuntime) takeIncomingAnswer() bool {
	if !r.cfg.VoiceWindow.Enabled {
		return true
	}
	if !r.windowOpen() {
		return false
	}
	r.voice.mu.Lock()
	defer r.voice.mu.Unlock()
	if r.voice.answers >= r.cfg.VoiceWindow.IncomingAnswers {
		return false
	}
	r.voice.answers++
	return true
}

func (r *gatewayRuntime) setDiagnosticOpener(o diagnosticOpener) {
	r.voice.mu.Lock()
	r.voice.opener = o
	r.voice.mu.Unlock()
}

// idleProof is the independent evidence for clearing the durable marker: the
// AT owner on Interface 2 reads fixed audio words, not the diagnostic stream
// that performed the restoration. It cannot prove buffer contents.
func (r *gatewayRuntime) idleProof(generation string) func(context.Context) error {
	return func(ctx context.Context) error {
		query := newBrokerATQuery(r.localClient(generation), ctx, time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond)
		return voice.VerifyIdle(query)
	}
}

// recover clears the in-memory latch and the durable marker, each only after
// the independent idle proof. Attempted at most once per process unless it
// follows a clean restoration of a call this process owned.
func (r *gatewayRuntime) recoverMedia(ctx context.Context, generation string) error {
	proof := r.idleProof(generation)
	r.voice.mu.Lock()
	fence := r.voice.fence
	r.voice.mu.Unlock()
	if fence == nil {
		return errors.New("media fence unavailable")
	}
	return errors.Join(r.voice.guard.Recover(ctx, proof), fence.ClearAfterProof(ctx, proof))
}

// windowAudio runs the post-call proof once media is closed cleanly. A close
// that reported any uncertainty leaves the marker for a restarted process.
type windowAudio struct {
	gateway.ModemAudio
	r          *gatewayRuntime
	generation string
}

func (a *windowAudio) Close() error {
	err := a.ModemAudio.Close()
	if err != nil {
		a.r.log.Warn("media restoration failed", "reason", classify(err))
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if perr := a.r.recoverMedia(ctx, a.generation); perr != nil {
		a.r.log.Warn("media marker kept after call", "reason", classify(perr))
	} else {
		a.r.log.Info("media marker cleared after verified idle proof")
	}
	return nil
}

func (r *gatewayRuntime) openWindowAudio(ctx context.Context) (gateway.ModemAudio, error) {
	if !r.hardwareVoiceEnabled() {
		return nil, errVoiceWindowClosed
	}
	generation := r.brokerGeneration
	r.voice.mu.Lock()
	opener, fence := r.voice.opener, r.voice.fence
	r.voice.mu.Unlock()
	if opener == nil || fence == nil || generation == "" {
		return nil, errors.New("voice window transport is not ready")
	}
	valid, err := r.hub.BindMockMedia(generation)
	if err != nil {
		return nil, err
	}
	query := newBrokerATQuery(r.localClient(generation), ctx, time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond)
	if err = voice.VerifyUplink(query); err != nil {
		return nil, err
	}
	open := func(run context.Context) (gateway.ManagedMedia, error) {
		stream, err := opener(valid)
		if err != nil {
			return nil, err
		}
		m, err := gateway.NewScopedManagedMedia(run, stream, valid)
		if err != nil {
			// The scoped duplex aborts and releases the stream on failure.
			return nil, err
		}
		return m, nil
	}
	m, err := r.voice.guard.OpenFenced(ctx, valid, fence, open)
	if err != nil && r.takeProofAttempt(generation) {
		// One independent attempt per USB generation for a marker left by an
		// earlier run or call. Anything not clearly idle stays locked.
		proofCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		rerr := r.recoverMedia(proofCtx, generation)
		cancel()
		if rerr != nil {
			return nil, errors.Join(err, rerr)
		}
		m, err = r.voice.guard.OpenFenced(ctx, valid, fence, open)
	}
	if err != nil {
		return nil, err
	}
	return &windowAudio{ModemAudio: m, r: r, generation: generation}, nil
}

func (r *gatewayRuntime) takeProofAttempt(generation string) bool {
	if generation == "" {
		return false
	}
	r.voice.mu.Lock()
	defer r.voice.mu.Unlock()
	if r.voice.proofTriedGen == generation {
		return false
	}
	r.voice.proofTriedGen = generation
	return true
}
