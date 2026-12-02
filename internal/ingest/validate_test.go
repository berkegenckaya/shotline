package ingest

import (
	"testing"
	"time"
)

func TestShotRequestValidate(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	valid := func() ShotRequest {
		return ShotRequest{Seq: 1, Club: "7i", BallSpeedMph: 120, LaunchAngleDeg: 16,
			SpinRpm: 7000, CapturedAt: now}
	}
	tests := []struct {
		name      string
		modify    func(s *ShotRequest) // geçerli atışı bozan fonksiyon
		wantField string               // hangi alanda hata bekliyoruz ("" = hata yok)
	}{
		{name: "valid shot", modify: func(s *ShotRequest) {}, wantField: ""},
		{name: "seq zero", modify: func(s *ShotRequest) { s.Seq = 0 }, wantField: "seq"},
		{name: "unknown club", modify: func(s *ShotRequest) { s.Club = "putter" }, wantField: "club"},
		{name: "ball_speed_mph 300 ", modify: func(s *ShotRequest) { s.BallSpeedMph = 300 }, wantField: "ball_speed_mph"},
		{name: "missing captured_at", modify: func(s *ShotRequest) {
			s.CapturedAt =
				time.Time{}
		}, wantField: "captured_at"},
		{name: "captured in the future", modify: func(s *ShotRequest) {
			s.CapturedAt =
				now.Add(time.Hour)
		}, wantField: "captured_at"},
		{name: "club speed too high", modify: func(s *ShotRequest) {
			v := 200.0          // önce bir değişken...
			s.ClubSpeedMph = &v // ...sonra onun adresi. &200.0 yazamazsın: sabitin adresini alamazsın

		}, wantField: "club_speed_mph"},
		{name: "club speed omitted is fine", modify: func(s *ShotRequest) {
			s.ClubSpeedMph = nil
		}, wantField: ""},
		// TODO: en az 5 durum daha ekle
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := valid()  // her durum için temiz, geçerli bir atış
			tt.modify(&s) // & = s'nin adresi; modify orijinal s'yi değiştirebilsin

			errs := s.Validate(now)

			if tt.wantField == "" {
				// Hata beklemiyoruz: Validate nil dönmeli.
				if errs != nil {
					t.Fatalf("expected no errors, got %v", errs)
				}
				return
			}

			// Hata bekliyoruz: map'te o alan olmalı.
			// "value, ok := map[key]" Go'da bir anahtarın var olup olmadığını sorma yöntemidir.

			if _, ok := errs[tt.wantField]; !ok {
				t.Fatalf("expected error on %q, got %v", tt.wantField, errs)
			}
		})
	}

	// TODO: döngüyü yaz

}
