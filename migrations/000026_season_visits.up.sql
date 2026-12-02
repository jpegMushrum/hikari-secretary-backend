CREATE TABLE santa_season_visits (
    season_id bigint NOT NULL REFERENCES santa_seasons(id) ON DELETE CASCADE,
    person_id bigint NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    PRIMARY KEY (season_id, person_id)
);

CREATE TABLE mascot_season_visits (
    season_id bigint NOT NULL REFERENCES mascot_seasons(id) ON DELETE CASCADE,
    person_id bigint NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    PRIMARY KEY (season_id, person_id)
);
