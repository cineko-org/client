-- Append-only history of what CGV showed. It holds no accounts, monitors or
-- bookings, so it can be analysed and handed on as it is.
create table if not exists showtimes (
	id integer generated always as identity primary key,
	showtime_id text not null unique,
	theater_id text,
	theater text,
	auditorium_id text,
	auditorium text,
	movie_id text,
	movie text,
	starts_at timestamptz,
	ends_at timestamptz,
	capacity integer
);
create index if not exists showtimes_starts_at on showtimes (starts_at);

create table if not exists free_seat_totals (
	showtime integer not null references showtimes (id),
	at timestamptz not null,
	previous_read timestamptz,
	free integer not null,
	primary key (showtime, at)
);

create table if not exists seat_changes (
	showtime integer not null references showtimes (id),
	at timestamptz not null,
	previous_read timestamptz,
	seat text not null,
	status text not null,
	available boolean not null,
	primary key (showtime, seat, at)
);

comment on table showtimes is 'Every showtime seen in a schedule. Its first row in free_seat_totals is when it was first listed.';
comment on table free_seat_totals is 'Free seats of a showtime as the schedule lists them, one row for each change.';
comment on column free_seat_totals.previous_read is 'When the value before was last read: the change happened between then and at. Null when that is not known, as after a restart.';
comment on table seat_changes is 'State of single seats. The first look at a showtime stores every seat, later ones only the changes. Only watched auditoriums are looked at.';
comment on column seat_changes.previous_read is 'When the seat was last read before: the change happened between then and at. Null when that is not known.';
comment on column seat_changes.available is 'Whether the seat could be chosen: status 00 and for sale.';
comment on column seat_changes.status is 'CGV''s seat status code: 00 free, 01 sold, 03 being ordered, 04 in progress. Some seats with 00 are not for sale.';
