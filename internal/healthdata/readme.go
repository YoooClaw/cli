package healthdata

import (
	"os"
	"path/filepath"

	"github.com/YoooClaw/cli/internal/fsutil"
)

const dailyReadme = `# Health data (v3)

Each YYYY-MM-DD.jsonl file is a complete daily snapshot. Replace snapshots rather than adding versions together.
Normalize providers by trimming whitespace and lowercasing. For the same date, healthkit takes precedence over other providers even when its collection is older. Once a HealthKit snapshot exists, non-Apple providers cannot replace it for that date. All non-Apple providers (including Android and HarmonyOS) share a priority level. At equal priority the later collectedAt wins; ties go to the last processed snapshot.

The header contains schemaVersion=3, date, timeZone, updatedAt and provider. Subsequent lines contain:
- Daily metrics with metric, name, value and unit, grouped by local calendar day.
- Complete sleep sessions (type=sleepSession), each including a summary and segments.
- Optional medications, workouts, intakeRecords and moods, with complete arrays in records.

Medication groups include name, dosage form, current archive/schedule status and doseEvents. A missing record does not establish a missed dose. Metadata reflects updatedAt. Only the collection day includes the full shareable medication list; historical dates include medications with recorded events. Medication events, intake and moods use the local date of startAt. Workouts belong to their start date and durationMinutes measures active duration. Intake details must not be added again to the merged daily water or caffeine metrics. Default lists, assets and memory batches summarize counts and latest observations for medication events, intake and moods. Use health-data get --date YYYY-MM-DD for the full arrays. Detail changes revise memory content.

## Sleep sessions

Assign sessions to the local date on which the record ends. Keep cross-midnight sessions together; one date can include overnight sleep and naps. startAt and endAt bound the first and last observed sleep segments, not bedtime or verified waking time. The client sorts by start, end and source ID, resolves overlaps in favor of the preferred source and fills gaps from other sources. Within one source, detailed stages take priority over unspecified. Gaps of at most 60 minutes between actual sleep segments belong to one session. These are product rules, independent of Apple's unpublished algorithms.

Session fields are id, startAt, endAt, sleepMinutes, stageMinutes, awakeMinutes, awakeningCount, longestAwakeMinutes, unknownMinutes, isPartial, sources and segments. sleepMinutes sums core, deep, rem and unspecified. Each ordered segment includes stage, startAt, endAt and source; timestamps retain milliseconds and offsets. Awake requires a record. Unknown gaps count as neither awake nor asleep. inBed is excluded. Round each endpoint to the nearest minute (30 seconds rounds up), then subtract and sum. Short segments can count as zero minutes. awakeningCount uses the original contiguous awake intervals, including intervals that round to zero minutes.

isPartial indicates contact with a query boundary. A false value does not confirm waking or full synchronization. Source IDs and names describe already merged observations. Read summaries first and request segments for stage order or specific awake times. GET /assets/health-data returns metrics and sleepSessions summaries. GET /assets/health-data/{date}/sleep-sessions/{id} pages through stages with revision and limit/cursor.

## Metrics and history

steps counts total steps. active_energy excludes resting expenditure. oxygen_saturation_average and body_fat_latest use percentages (98 means 98%). Keep hrv_sdnn separate from RMSSD. workout_*_minutes is the full active duration assigned to the start date, and workout_sessions counts sessions. Do not add apple_exercise_minutes to these totals. The client merges sources for quantities and workouts.

Missing metrics are unknown; they do not establish zero or denied permission. updatedAt is the collection time at query start; today is a partial day. Legacy v1/v2 files are neither read, migrated nor deleted. A new v3 upload replaces that date's file. Sleep IDs can change when start times or sources change, so replace the complete daily snapshot.
`

func (s *Storage) ensureDailyReadme() error {
	path := filepath.Join(s.dir, "README.md")
	if raw, err := os.ReadFile(path); err == nil && string(raw) == dailyReadme {
		return nil
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return fsutil.WriteAtomic(path, []byte(dailyReadme), fsutil.SecretFileMode)
}
