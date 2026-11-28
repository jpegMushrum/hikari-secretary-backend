-- Activate already-prepared ballots without changing the order of any ballot
-- that was in progress before the upgrade.
WITH slots AS (
    SELECT v.season_id, v.round, v.person_id,
           row_number() OVER (PARTITION BY v.season_id, v.round ORDER BY random(), v.person_id) - 1 AS slot
    FROM mascot_voters v
    JOIN mascot_seasons s ON (s.id, s.round) = (v.season_id, v.round)
    WHERE s.phase = 'readiness' AND NOT v.excluded
)
UPDATE mascot_voters v SET ballot_slot = slots.slot
FROM slots WHERE (v.season_id, v.round, v.person_id) = (slots.season_id, slots.round, slots.person_id);

-- A running runoff admits everyone who answered in round one. Retain both
-- existing exclusions and answers already cast under the previous rules.
UPDATE mascot_voters v SET excluded = true
FROM mascot_seasons s
WHERE (s.id, s.round) = (v.season_id, v.round) AND s.round > 1
  AND s.phase IN ('readiness', 'voting')
  AND NOT EXISTS (SELECT FROM mascot_answers a WHERE a.season_id=s.id AND a.round=1 AND a.person_id=v.person_id);

WITH missing AS (
    SELECT DISTINCT s.id, s.round, a.person_id
    FROM mascot_seasons s JOIN mascot_answers a ON a.season_id=s.id AND a.round=1
    WHERE s.round > 1 AND s.phase IN ('readiness', 'voting')
      AND NOT EXISTS (SELECT FROM mascot_voters v WHERE (v.season_id,v.round,v.person_id)=(s.id,s.round,a.person_id))
)
INSERT INTO mascot_voters(season_id,round,person_id,ballot_slot)
SELECT id, round, person_id,
       coalesce((SELECT max(v.ballot_slot) FROM mascot_voters v WHERE v.season_id=m.id AND v.round=m.round), -1)
       + row_number() OVER (PARTITION BY id, round ORDER BY random(), person_id)
FROM missing m;

UPDATE mascot_rounds r SET status='voting' FROM mascot_seasons s
WHERE (r.season_id,r.number)=(s.id,s.round) AND s.phase='readiness';
UPDATE mascot_seasons SET phase='voting' WHERE phase='readiness';

-- Removing an ineligible voter can leave a runoff with no outstanding cards.
-- Finish it here: no further vote is needed to trigger the usual transition.
WITH finished AS (
    UPDATE mascot_rounds r SET status = 'finished'
    FROM mascot_seasons s
    WHERE (r.season_id, r.number) = (s.id, s.round)
      AND s.phase = 'voting' AND r.number > 1
      AND EXISTS (
          SELECT FROM mascot_voters v
          WHERE (v.season_id, v.round) = (s.id, s.round) AND NOT v.excluded
      )
      AND NOT EXISTS (
          SELECT FROM mascot_voters v JOIN mascot_candidates c USING (season_id, round)
          WHERE (v.season_id, v.round) = (s.id, s.round) AND NOT v.excluded
            AND NOT EXISTS (
                SELECT FROM mascot_answers a
                WHERE (a.season_id, a.round, a.person_id, a.entry_id) =
                      (v.season_id, v.round, v.person_id, c.entry_id)
            )
      )
    RETURNING r.season_id, r.number
), scores AS (
    -- Count every accepted like, including answers cast under the old rules.
    SELECT f.season_id, c.entry_id,
           rank() OVER (PARTITION BY f.season_id ORDER BY count(a.person_id) FILTER (WHERE a.liked) DESC) AS place
    FROM finished f JOIN mascot_candidates c ON (c.season_id, c.round) = (f.season_id, f.number)
    LEFT JOIN mascot_answers a ON (a.season_id, a.round, a.entry_id) = (c.season_id, c.round, c.entry_id)
    GROUP BY f.season_id, c.entry_id
), winners AS (
    SELECT season_id, CASE WHEN count(*) = 1 THEN min(entry_id) END AS winner_id
    FROM scores WHERE place = 1 GROUP BY season_id
)
UPDATE mascot_seasons s SET phase = 'results', winner_id = w.winner_id
FROM winners w WHERE s.id = w.season_id;
