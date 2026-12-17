package main

// CloudWatch logs and metrics, shared by every service: a resource only has to
// name its log group and/or its metric namespace and dimension.

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

type metricSpec struct {
	namespace, dimension, value string
	names                       []metricName
}

type metricName struct{ name, stat, dim, value string }

func metricsOf(namespace, dimension, value string, names ...string) *metricSpec {
	s := &metricSpec{namespace: namespace, dimension: dimension, value: value}
	for _, n := range names {
		part := strings.SplitN(n, ":", 3)
		m := metricName{name: part[0], stat: "Average"}
		if len(part) > 1 {
			m.stat = part[1]
		}
		if len(part) > 2 {
			m.dim, m.value, _ = strings.Cut(part[2], "=")
		}
		s.names = append(s.names, m)
	}
	return s
}

const (
	maxLogPages = 20
	maxLogLines = 2000
)

// fetchLogs returns the newest events of the group within window, oldest first.
func fetchLogs(ctx context.Context, cfg aws.Config, group string, window time.Duration, pattern string) (string, error) {
	in := &cloudwatchlogs.FilterLogEventsInput{
		LogGroupName: aws.String(group),
		StartTime:    aws.Int64(time.Now().Add(-window).UnixMilli()),
	}
	if pattern != "" {
		in.FilterPattern = &pattern
	}
	p := cloudwatchlogs.NewFilterLogEventsPaginator(cloudwatchlogs.NewFromConfig(cfg), in)
	var lines []string
	pages, cut := 0, false
	for p.HasMorePages() {
		// ponytail: pages oldest-first and stops at maxLogPages, so a very busy
		// group misses its newest events; narrow the window, or use StartLiveTail.
		if pages++; pages > maxLogPages {
			cut = true
			break
		}
		out, err := p.NextPage(ctx)
		if err != nil {
			return "", err
		}
		for _, e := range out.Events {
			ts := time.UnixMilli(aws.ToInt64(e.Timestamp)).Format("01-02 15:04:05")
			msg := strings.TrimRight(aws.ToString(e.Message), "\r\n")
			lines = append(lines, ts+"  "+strings.ReplaceAll(msg, "\n", "\n                "))
		}
		if len(lines) > maxLogLines {
			lines = lines[len(lines)-maxLogLines:]
		}
	}
	if len(lines) == 0 && !cut {
		return fmt.Sprintf("No events in the last %s. Press ] for a longer window.", short(window)), nil
	}
	if cut {
		lines = append(lines, "", "!! Too many events: the newest are NOT shown. Press [ for a shorter window.")
	}
	return strings.Join(lines, "\n"), nil
}

type chart struct {
	name, stat string
	values     []float64 // NaN = no datapoint
}

func fetchMetrics(ctx context.Context, cfg aws.Config, spec metricSpec, window time.Duration) (string, []chart, error) {
	const points = 60
	// CloudWatch periods must be a multiple of 60 seconds.
	period := max(time.Minute, (window / points).Truncate(time.Minute))
	if spec.namespace == "AWS/S3" { // S3 reports storage once a day
		window, period = max(window, 14*24*time.Hour), 24*time.Hour
	}
	if spec.namespace == "AWS/CloudFront" { // global, published in us-east-1
		cfg.Region = "us-east-1"
	}
	end := time.Now().Truncate(period).Add(period)
	start := end.Add(-window)

	var queries []cwtypes.MetricDataQuery
	spec.names = slices.Clone(spec.names)
	for i, m := range spec.names {
		if m.value == "$ACCOUNT" {
			out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
			if err != nil {
				return "", nil, err
			}
			spec.names[i].value = aws.ToString(out.Account)
		}
	}
	for i, m := range spec.names {
		dims := []cwtypes.Dimension{{Name: aws.String(spec.dimension), Value: aws.String(spec.value)}}
		if m.dim != "" {
			dims = append(dims, cwtypes.Dimension{Name: aws.String(m.dim), Value: aws.String(m.value)})
		}
		queries = append(queries, cwtypes.MetricDataQuery{
			Id: aws.String(fmt.Sprintf("m%d", i)),
			MetricStat: &cwtypes.MetricStat{
				Period: aws.Int32(int32(period.Seconds())),
				Stat:   aws.String(m.stat),
				Metric: &cwtypes.Metric{
					Namespace:  aws.String(spec.namespace),
					MetricName: aws.String(m.name),
					Dimensions: dims,
				},
			},
		})
	}
	series := map[string][]float64{}
	n := int(window / period)
	p := cloudwatch.NewGetMetricDataPaginator(cloudwatch.NewFromConfig(cfg), &cloudwatch.GetMetricDataInput{
		MetricDataQueries: queries, StartTime: &start, EndTime: &end,
	})
	for p.HasMorePages() {
		out, err := p.NextPage(ctx)
		if err != nil {
			return "", nil, err
		}
		for _, r := range out.MetricDataResults {
			id := aws.ToString(r.Id)
			if series[id] == nil {
				series[id] = slices.Repeat([]float64{math.NaN()}, n)
			}
			for i, t := range r.Timestamps {
				if b := int(t.Sub(start) / period); b >= 0 && b < n && i < len(r.Values) {
					series[id][b] = r.Values[i]
				}
			}
		}
	}
	var charts []chart
	for i, m := range spec.names {
		v := series[fmt.Sprintf("m%d", i)]
		if v == nil {
			v = slices.Repeat([]float64{math.NaN()}, n)
		}
		charts = append(charts, chart{m.name, m.stat, v})
	}
	return fmt.Sprintf("%s  %s=%s  ·  %s per point", spec.namespace, spec.dimension, spec.value, short(period)), charts, nil
}

func short(d time.Duration) string {
	switch {
	case d >= 24*time.Hour && d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}
