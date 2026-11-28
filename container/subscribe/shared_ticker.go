package subscribe

import (
	"sync"
	"time"

	lctx "github.com/leoheung/go-patterns/container/context"
	"github.com/leoheung/go-patterns/container/safeslice"
	"github.com/leoheung/go-patterns/utils"
)

// SharedTicker 共享节拍器（provider 惯用法，notify_worker 同款骨架）：
// 一个 bg goroutine 按 every 节拍（sleep）向全部订阅者 TryEnqueue 当前
// 时刻（满则丢拍——轮询语义下拍自来，绝不阻塞扇出）。不用 time.Ticker：
// 节拍即 sleep，暂停/恢复直接复用 RenewableContext 语义（Cancel 立即打断
// 在途 sleep，worker 停车等 Reactivate；恢复后节拍从头起算）。构造即暂停
// （不 Resume 不发拍）。退订只摘扇出表、不 close 频道——close 会让 select
// 接收端永远就绪变忙转；退订后的频道无新拍，随订阅方退出一起 GC。
//
// 暂停是节拍级（全局对全部订阅者生效）：消费者的暂停请各自持 ctx
// （yuumi 的 LCD 与 LobbyParty 各自自持 RenewableContext，beat 常开、
// 不参与相位驱动）；需要独立节奏的消费者自建一个 SharedTicker——
// 共享单位就是节拍器本身。
type SharedTicker struct {
	every       time.Duration
	subscribers *safeslice.SafeSlice[chan time.Time]
	ctx         *lctx.RenewableContext[any]
	quit        chan struct{}
	once        sync.Once
}

// NewSharedTicker 构造即暂停（LCD 先例：不 Resume 不发拍）。
func NewSharedTicker(every time.Duration) *SharedTicker {
	t := &SharedTicker{
		every:       every,
		subscribers: safeslice.NewSafeSlice[chan time.Time](0, 0),
		ctx:         lctx.NewRenewableContext[any](nil, nil),
		quit:        make(chan struct{}),
	}
	t.Pause() // 先停再起 loop：首循环头即检出暂停停车，无先发一拍的窗口
	go t.loop()
	return t
}

// Subscribe 注册一个节拍接收频道（缓冲 buffer）；返回退订函数（只摘表）。
func (t *SharedTicker) Subscribe(buffer int) (<-chan time.Time, func()) {
	if buffer < 0 {
		buffer = 0
	}
	ch := make(chan time.Time, buffer)
	t.subscribers.Append(ch)
	unsub := func() {
		t.subscribers.RemoveIf(func(c chan time.Time) bool { return c == ch })
	}
	return ch, unsub
}

// Pause 暂停节拍（Cancel：立即打断在途 sleep）。
func (t *SharedTicker) Pause() { t.ctx.Cancel() }

// Resume 恢复节拍；重复 Resume 的 "still alive" 错误吞掉（幂等，
// lcd_events 同款）。
func (t *SharedTicker) Resume() { _ = t.ctx.Reactivate(nil) }

// Stop 永久停（幂等）：睡眠中与停车中两条路径都能退出。
func (t *SharedTicker) Stop() {
	t.once.Do(func() {
		close(t.quit)
		t.ctx.Cancel()
	})
}

// loop notify_worker 同款骨架：循环头查暂停（停车等 Reactivate，含退出
// 路径）→ sleep 一拍（Pause 打断在途 sleep 回循环头重判）→ 广播当前时刻。
func (t *SharedTicker) loop() {
	resume_ch := t.ctx.SubscribeReactivation()
	for {
		_, paused := utils.TryDequeue(t.ctx.Done())
		if paused {
			select {
			case <-t.quit:
				return
			case <-resume_ch:
			case <-time.After(t.every):
				// 丢唤醒兜底：Cancel 与 Reactivate 几乎同时、投递早于
				// park 时 resume_ch 信号被丢——按节拍醒来重估 ctx，自愈。
			}
		}
		select {
		case <-t.quit:
			return
		case <-t.ctx.Done():
			continue // Pause 打断在途 sleep → 回循环头重新判定
		case <-time.After(t.every):
		}
		now := time.Now()
		t.subscribers.Range(func(_ int, ch chan time.Time) bool {
			utils.TryEnqueue(ch, now)
			return true
		})
	}
}
