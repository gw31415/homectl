package presence

// VPS で常駐し、位置情報 (OwnTracks の HTTP) と Pi での確認を合わせて在宅を判定する。
//
//	away  家の半径の外
//	near  半径の中だが、家の Wi-Fi にはいない (帰ってくる途中、家の前など)
//	home  家の Wi-Fi にいる
//
// Pi に確かめさせるのは半径の中にいるあいだだけ。外にいるときは Pi に何もさせない。
// 家電をどう動かすかはここでは決めない。GET /presence で読むか、on_change のコマンドで受ける。

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

const (
	Away = "away"
	Near = "near"
	Home = "home"
)

type Config struct {
	Listen string `json:"listen"` // 例 100.64.0.1:8765 (tailnet のアドレスだけで待つ)
	Home   struct {
		Lat     float64 `json:"lat"`
		Lon     float64 `json:"lon"`
		RadiusM float64 `json:"radius_m"`
	} `json:"home"`
	MAC   string            `json:"mac"`
	Users map[string]string `json:"users"` // Basic 認証 (OwnTracks と API で共通)
	// Check は Pi で確かめるコマンド。末尾に --mac <MAC> を付けて呼び、CheckResult の JSON を読む。
	Check    []string `json:"check"`
	OnChange []string `json:"on_change"` // 状態が変わったら呼ぶ。標準入力に Status の JSON
	State    string   `json:"state_file"`
	Interval struct {
		Near     int `json:"near"`      // near のあいだに確かめる間隔 (秒)
		NearSlow int `json:"near_slow"` // near が 30 分続いたあとの間隔
		Home     int `json:"home"`      // home のあいだに確かめる間隔
	} `json:"interval"`
	AwayAfter int `json:"away_after"` // home から near に戻すまで、見えない時間が続く秒数
}

func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.MAC, err = NormalizeMAC(c.MAC); err != nil {
		return nil, err
	}
	if c.Home.RadiusM <= 0 {
		c.Home.RadiusM = 300
	}
	if c.Listen == "" {
		return nil, errors.New("listen を書く")
	}
	if len(c.Users) == 0 {
		return nil, errors.New("users (Basic 認証) を書く")
	}
	if len(c.Check) == 0 {
		c.Check = []string{"homectl", "presence", "check"}
	}
	def := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&c.Interval.Near, 60)
	def(&c.Interval.NearSlow, 300)
	def(&c.Interval.Home, 300)
	def(&c.AwayAfter, 600)
	return c, nil
}

// Location は最後に届いた位置。
type Location struct {
	Lat       float64   `json:"lat"`
	Lon       float64   `json:"lon"`
	AccuracyM float64   `json:"accuracy_m"`
	DistanceM float64   `json:"distance_m"`
	Inside    bool      `json:"inside"`
	At        time.Time `json:"at"`
}

type Wifi struct {
	Present   bool      `json:"present"`
	IP        string    `json:"ip,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
	Error     string    `json:"error,omitempty"`
}

// Status は GET /presence と on_change に渡すもの。
type Status struct {
	State    string    `json:"state"`
	Since    time.Time `json:"since"`
	Previous string    `json:"previous,omitempty"`
	Location *Location `json:"location"` // まだ届いていなければ null (そのあいだは半径の中として扱う)
	Wifi     Wifi      `json:"wifi"`
}

type Server struct {
	cfg   *Config
	check func(ctx context.Context) (CheckResult, error)
	now   func() time.Time

	mu        sync.Mutex
	st        Status
	nextCheck time.Time
	wake      chan struct{}
	hooks     chan Status
}

func NewServer(cfg *Config) *Server {
	s := &Server{cfg: cfg, now: time.Now, wake: make(chan struct{}, 1), hooks: make(chan Status, 16)}
	s.check = s.runCheck
	s.st = Status{State: Near, Since: s.now()}
	if cfg.State != "" {
		if b, err := os.ReadFile(cfg.State); err == nil {
			json.Unmarshal(b, &s.st)
		}
	}
	return s
}

// Distance は 2 点間の距離 (m)。
func Distance(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371000.0
	rad := math.Pi / 180
	dlat, dlon := (lat2-lat1)*rad, (lon2-lon1)*rad
	a := math.Sin(dlat/2)*math.Sin(dlat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dlon/2)*math.Sin(dlon/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(a)))
}

// SetLocation は位置を記録する。精度の円が家の円に掛かっていれば中とみなす (Pi に聞く回数が少し増えるだけで害はない)。
func (s *Server) SetLocation(lat, lon, acc float64, at time.Time) {
	d := Distance(s.cfg.Home.Lat, s.cfg.Home.Lon, lat, lon)
	loc := &Location{Lat: lat, Lon: lon, AccuracyM: acc, DistanceM: math.Round(d), Inside: d-acc <= s.cfg.Home.RadiusM, At: at}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Location != nil && at.Before(s.st.Location.At) {
		return // 古い位置が後から届いた (OwnTracks は送れなかった分をまとめて送る)
	}
	wasInside := s.inside()
	s.st.Location = loc
	switch {
	case !loc.Inside:
		s.st.Wifi.Present = false
		s.setState(Away)
	case !wasInside:
		s.setState(Near)
		s.nextCheck = time.Time{} // 入ってきたらすぐ確かめる
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	s.save()
}

func (s *Server) inside() bool { return s.st.Location == nil || s.st.Location.Inside }

// setState は mu を持って呼ぶ。
func (s *Server) setState(st string) {
	if s.st.State == st {
		return
	}
	s.st.Previous, s.st.State, s.st.Since = s.st.State, st, s.now()
	select {
	case s.hooks <- s.st:
	default:
		log.Printf("on_change が詰まっているので %s を捨てた", st)
	}
}

func (s *Server) save() {
	if s.cfg.State == "" {
		return
	}
	b, _ := json.MarshalIndent(s.st, "", "  ")
	os.MkdirAll(filepath.Dir(s.cfg.State), 0o700)
	tmp := s.cfg.State + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, s.cfg.State)
	}
}

// Status は今の状態の写し。
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	if st.Location != nil {
		l := *st.Location
		st.Location = &l
	}
	return st
}

// Step は必要なら Pi に確かめさせ、次に呼ぶまでの時間を返す。
func (s *Server) Step(ctx context.Context, force bool) time.Duration {
	s.mu.Lock()
	if !s.inside() {
		s.mu.Unlock()
		return time.Hour // 位置が届けば wake で起きる
	}
	if !force && s.now().Before(s.nextCheck) {
		d := s.nextCheck.Sub(s.now())
		s.mu.Unlock()
		return d
	}
	s.mu.Unlock()

	r, err := s.check(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.save()
	now := s.now()
	if !s.inside() { // 確かめているあいだに外に出た
		return time.Hour
	}
	s.st.Wifi.CheckedAt = now
	if err != nil {
		s.st.Wifi.Error = err.Error()
		s.nextCheck = now.Add(time.Duration(s.cfg.Interval.Near) * time.Second)
		return s.nextCheck.Sub(now)
	}
	s.st.Wifi.Error = ""
	if r.Present {
		s.st.Wifi.Present, s.st.Wifi.IP, s.st.Wifi.LastSeen = true, r.IP, now
		s.setState(Home)
	} else {
		s.st.Wifi.Present = false
		// ロック中の iPhone はたまに答えないので、しばらく見えなかったときだけ home をやめる
		if s.st.State != Home || now.Sub(s.st.Wifi.LastSeen) >= time.Duration(s.cfg.AwayAfter)*time.Second {
			s.setState(Near)
		}
	}
	iv := s.cfg.Interval.Home
	if s.st.State == Near {
		iv = s.cfg.Interval.Near
		if now.Sub(s.st.Since) >= 30*time.Minute {
			iv = s.cfg.Interval.NearSlow
		}
	}
	s.nextCheck = now.Add(time.Duration(iv) * time.Second)
	return s.nextCheck.Sub(now)
}

func (s *Server) runCheck(ctx context.Context) (CheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	args := append(append([]string{}, s.cfg.Check[1:]...), "--mac", s.cfg.MAC)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, s.cfg.Check[0], args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return CheckResult{}, fmt.Errorf("%v: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	var r CheckResult
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return r, fmt.Errorf("確認の結果を読めない: %q", out)
	}
	return r, nil
}

func (s *Server) runHooks(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case st := <-s.hooks:
			if len(s.cfg.OnChange) == 0 {
				continue
			}
			b, _ := json.Marshal(st)
			hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			cmd := exec.CommandContext(hctx, s.cfg.OnChange[0], s.cfg.OnChange[1:]...)
			cmd.Stdin = bytes.NewReader(b)
			cmd.Env = append(os.Environ(), "PRESENCE_STATE="+st.State, "PRESENCE_PREVIOUS="+st.Previous)
			if out, err := cmd.CombinedOutput(); err != nil {
				log.Printf("on_change (%s): %v: %s", st.State, err, bytes.TrimSpace(out))
			}
			cancel()
		}
	}
}

// Run は確認のループと HTTP を動かす。
func (s *Server) Run(ctx context.Context) error {
	go s.runHooks(ctx)
	force := make(chan chan Status)
	go func() {
		for {
			d := s.Step(ctx, false)
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			case <-s.wake:
			case reply := <-force:
				s.Step(ctx, true)
				reply <- s.Status()
			}
		}
	}()
	srv := &http.Server{Addr: s.cfg.Listen, Handler: s.Handler(force), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	log.Printf("presence: %s で待つ", s.cfg.Listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// owntracks は OwnTracks の HTTP モードで届く JSON (location と transition だけ使う)。
type owntracks struct {
	Type string  `json:"_type"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
	Acc  float64 `json:"acc"`
	Tst  int64   `json:"tst"`
}

func (s *Server) authed(r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	want, found := s.cfg.Users[u]
	return ok && found && subtle.ConstantTimeCompare([]byte(p), []byte(want)) == 1
}

func (s *Server) Handler(force chan chan Status) http.Handler {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /presence", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.Status())
	})
	// 今すぐ Pi に確かめさせる (半径の外なら何もしない)
	mux.HandleFunc("POST /presence/check", func(w http.ResponseWriter, r *http.Request) {
		reply := make(chan Status, 1)
		select {
		case force <- reply:
			select {
			case st := <-reply:
				writeJSON(w, st)
			case <-r.Context().Done():
			}
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("POST /owntracks", func(w http.ResponseWriter, r *http.Request) {
		var m owntracks
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&m); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if (m.Type == "location" || m.Type == "transition") && (m.Lat != 0 || m.Lon != 0) {
			at := s.now()
			if m.Tst > 0 {
				at = time.Unix(m.Tst, 0)
			}
			s.SetLocation(m.Lat, m.Lon, m.Acc, at)
		}
		writeJSON(w, []any{}) // OwnTracks は配列の返事を待つ
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="presence"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
