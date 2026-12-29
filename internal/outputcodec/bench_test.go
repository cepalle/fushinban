// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"context"
	"fmt"
	"testing"
)

func BenchmarkOutputMutualization(b *testing.B) {
	const hostCount = 100
	hosts := make([]string, hostCount)
	outputs := make([]string, hostCount)
	samples := make([][]byte, 24)
	var rawTotal int
	for i := range hostCount {
		hosts[i] = fmt.Sprintf("prod-app-%04d", i)
		outputs[i] = makeSyntheticCustomOutput(hosts[i], i)
		rawTotal += len(outputs[i])
		if i < len(samples) {
			samples[i] = []byte(outputs[i])
		}
	}
	fk := FamilyKey("service", "check_custom_bench", "Bench")
	dict, err := TrainDictionary(fk, samples)
	if err != nil {
		b.Fatalf("TrainDictionary: %v", err)
	}

	standaloneCodec, err := NewCodec(CodecOptions{})
	if err != nil {
		b.Fatalf("NewCodec standalone: %v", err)
	}
	defer standaloneCodec.Close()

	dictCodec, err := NewCodec(CodecOptions{})
	if err != nil {
		b.Fatalf("NewCodec dict: %v", err)
	}
	defer dictCodec.Close()
	if err := dictCodec.RegisterDictionary(dict); err != nil {
		b.Fatalf("RegisterDictionary: %v", err)
	}

	var compactPrivTotal, standaloneTotal, dictTotal int
	standaloneBlobs := make([][]byte, hostCount)
	dictBlobs := make([][]byte, hostCount)
	compacted := make([]CompactText, hostCount)
	for i := range hostCount {
		compacted[i] = Compact(outputs[i], hosts[i])
		compactPrivTotal += compacted[i].PrivateBytes()
		_, sBlob, _ := standaloneCodec.Encode(fk, outputs[i])
		standaloneBlobs[i] = sBlob
		standaloneTotal += len(sBlob)
		_, dBlob, _ := dictCodec.Encode(fk, outputs[i])
		dictBlobs[i] = dBlob
		dictTotal += len(dBlob)
	}

	b.Run("Raw_Read", func(b *testing.B) {
		b.ReportMetric(float64(rawTotal)/hostCount, "bytes/obj")
		var sink, idx int
		for b.Loop() {
			sink += len(outputs[idx%hostCount])
			idx++
		}
		_ = sink
	})

	b.Run("CompactText_Build", func(b *testing.B) {
		b.ReportMetric(float64(compactPrivTotal)/hostCount, "bytes/obj")
		var sink CompactText
		idx := 0
		for b.Loop() {
			i := idx % hostCount
			idx++
			sink = Compact(outputs[i], hosts[i])
		}
		_ = sink
	})

	b.Run("CompactText_String", func(b *testing.B) {
		b.ReportMetric(float64(compactPrivTotal)/hostCount, "bytes/obj")
		var sink string
		idx := 0
		for b.Loop() {
			sink = compacted[idx%hostCount].String()
			idx++
		}
		_ = sink
	})

	b.Run("StandaloneZstd_Encode", func(b *testing.B) {
		b.ReportMetric(float64(standaloneTotal)/hostCount, "bytes/obj")
		idx := 0
		for b.Loop() {
			_, _, _ = standaloneCodec.Encode(fk, outputs[idx%hostCount])
			idx++
		}
	})

	b.Run("StandaloneZstd_Decode", func(b *testing.B) {
		b.ReportMetric(float64(standaloneTotal)/hostCount, "bytes/obj")
		ctx := context.Background()
		idx := 0
		for b.Loop() {
			if _, err := standaloneCodec.Decode(ctx, 0, standaloneBlobs[idx%hostCount]); err != nil {
				b.Fatal(err)
			}
			idx++
		}
	})

	b.Run("FamilyDictZstd_Encode", func(b *testing.B) {
		b.ReportMetric(float64(dictTotal)/hostCount, "bytes/obj")
		idx := 0
		for b.Loop() {
			_, _, _ = dictCodec.Encode(fk, outputs[idx%hostCount])
			idx++
		}
	})

	b.Run("FamilyDictZstd_Decode", func(b *testing.B) {
		b.ReportMetric(float64(dictTotal)/hostCount, "bytes/obj")
		ctx := context.Background()
		idx := 0
		for b.Loop() {
			if _, err := dictCodec.Decode(ctx, dict.ID, dictBlobs[idx%hostCount]); err != nil {
				b.Fatal(err)
			}
			idx++
		}
	})
}
