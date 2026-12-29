# Changelog

## [2.10.0](https://github.com/cineko-org/client/compare/v2.9.0...v2.10.0) (2026-12-29)


### Features

* keep seat history in PostgreSQL ([#91](https://github.com/cineko-org/client/issues/91)) ([5ceec3b](https://github.com/cineko-org/client/commit/5ceec3b1d910edeaa897498a967fe1b60abb4ee0))
* look at showtimes on open seat pages and react to freed seats first ([#89](https://github.com/cineko-org/client/issues/89)) ([00bfa57](https://github.com/cineko-org/client/commit/00bfa57e6f90d53c10158cadb52985230d266f0d))
* open showtimes that just freed seats before the rotation ([#86](https://github.com/cineko-org/client/issues/86)) ([b729ebe](https://github.com/cineko-org/client/commit/b729ebee99f27aec24845ea1261ad6f159f3c691))
* serve several signed-in people from one server ([#79](https://github.com/cineko-org/client/issues/79)) ([f2ff346](https://github.com/cineko-org/client/commit/f2ff346794178219d9a43bfd177d7dbdc970459a))
* take operators from the operate permission and add sign-out ([#83](https://github.com/cineko-org/client/issues/83)) ([cbfcf0e](https://github.com/cineko-org/client/commit/cbfcf0e80d795efe7f12541d58295e4351f1c20a))


### Bug Fixes

* extend a seat hold once and keep the payment window in view ([#95](https://github.com/cineko-org/client/issues/95)) ([f0fd361](https://github.com/cineko-org/client/commit/f0fd3617512edba4dfa9fbc0ea1268c6eda98f32))
* keep asking for dates that CGV lists before it sells them ([#94](https://github.com/cineko-org/client/issues/94)) ([6d1a6a9](https://github.com/cineko-org/client/commit/6d1a6a9f5bee7125a79a75a40503f9bf5a54a5a8))
* keep CGV token refreshes out of the network error list ([#77](https://github.com/cineko-org/client/issues/77)) ([02dc633](https://github.com/cineko-org/client/commit/02dc633ca8687884aaf2e8c0b60493bd5708ae1d))
* keep client.log below a fixed size ([#90](https://github.com/cineko-org/client/issues/90)) ([770ec0a](https://github.com/cineko-org/client/commit/770ec0abc51f0782363ea71f156d1eac65e1e2c0))
* keep the showtime opening baseline across restarts ([#85](https://github.com/cineko-org/client/issues/85)) ([ccacae3](https://github.com/cineko-org/client/commit/ccacae3ce71d2d394ecc4c9ced01fc4181751303))
* show how many preset seats the summary leaves out ([#81](https://github.com/cineko-org/client/issues/81)) ([549e47f](https://github.com/cineko-org/client/commit/549e47fd61353225d27cb5b49e06a634efbcf0cc))
* stop a failing page load from saving notices in a loop ([#80](https://github.com/cineko-org/client/issues/80)) ([27e6d83](https://github.com/cineko-org/client/commit/27e6d83a88973c420810656b08ba385e6d12304c))
* stop pages from rereading the whole catalog on every scanner change ([#82](https://github.com/cineko-org/client/issues/82)) ([bd45be2](https://github.com/cineko-org/client/commit/bd45be265ac7726e546c7ca49304c59b2bd957f5))
* wait in CGV's line instead of loading the page again ([#92](https://github.com/cineko-org/client/issues/92)) ([f769855](https://github.com/cineko-org/client/commit/f769855467b9cbfb304ddb13f9628084c63e4fd3))
* win seats other people want too ([#93](https://github.com/cineko-org/client/issues/93)) ([6374cac](https://github.com/cineko-org/client/commit/6374cac2587b493d5c9313d2519f327897f21925))

## [2.9.0](https://github.com/cineko-org/client/compare/v2.8.10...v2.9.0) (2026-12-20)


### Features

* run the client as a Docker local server ([#73](https://github.com/cineko-org/client/issues/73)) ([6320a59](https://github.com/cineko-org/client/commit/6320a59c72661eb63a33d52db5259e8127f1de42))

## [2.8.10](https://github.com/cineko-org/client/compare/v2.8.9...v2.8.10) (2026-09-09)


### Bug Fixes

* keep booking windows inactive and share query failure backoff ([#61](https://github.com/cineko-org/client/issues/61)) ([0297d71](https://github.com/cineko-org/client/commit/0297d71287d4d401c6749edf3661f4ab52f61324))

## [2.8.9](https://github.com/cineko-org/client/compare/v2.8.8...v2.8.9) (2026-09-09)


### Bug Fixes

* check every matching date in each monitoring cycle ([#59](https://github.com/cineko-org/client/issues/59)) ([c464abb](https://github.com/cineko-org/client/commit/c464abbc8bca1db5f0c09815fad0653b2392b770))

## [2.8.8](https://github.com/cineko-org/client/compare/v2.8.7...v2.8.8) (2026-09-08)


### Bug Fixes

* share movie calendars and pace schedule detail scans ([#57](https://github.com/cineko-org/client/issues/57)) ([f64df10](https://github.com/cineko-org/client/commit/f64df10f6b5d682d38419e8916f958c5120e8747))

## [2.8.7](https://github.com/cineko-org/client/compare/v2.8.6...v2.8.7) (2026-09-08)


### Bug Fixes

* remove the duplicate exit action from the app header ([#55](https://github.com/cineko-org/client/issues/55)) ([c2be17e](https://github.com/cineko-org/client/commit/c2be17ea3c34ea0e6d6aeba78d9804b73acba28d))

## [2.8.6](https://github.com/cineko-org/client/compare/v2.8.5...v2.8.6) (2026-09-08)


### Bug Fixes

* restore the Client window when Launcher activates it ([#53](https://github.com/cineko-org/client/issues/53)) ([c584821](https://github.com/cineko-org/client/commit/c58482103320b76673aae07e94f25b6ff9eb6889))

## [2.8.5](https://github.com/cineko-org/client/compare/v2.8.4...v2.8.5) (2026-09-08)


### Bug Fixes

* serve complete runtime updates from GitHub Releases ([#50](https://github.com/cineko-org/client/issues/50)) ([50c7fa0](https://github.com/cineko-org/client/commit/50c7fa0e942049a229da0b2149527c0595f2c533))

## [2.8.4](https://github.com/cineko-org/client/compare/v2.8.3...v2.8.4) (2026-09-08)


### Bug Fixes

* stabilize monitoring runtime, SOXY routing and booking ownership ([#48](https://github.com/cineko-org/client/issues/48)) ([00699da](https://github.com/cineko-org/client/commit/00699da4b237aa9386a4e8e802f3c35b54d1da01))

## [2.8.3](https://github.com/cineko-org/client/compare/v2.8.2...v2.8.3) (2026-08-31)


### Bug Fixes

* consume quiet probe browser logging ([#44](https://github.com/cineko-org/client/issues/44)) ([5c0966e](https://github.com/cineko-org/client/commit/5c0966e8d5ab5d52f55e582e616eda05c267212c))

## [2.8.2](https://github.com/cineko-org/client/compare/v2.8.1...v2.8.2) (2026-08-31)


### Bug Fixes

* make local monitoring bounded and observable ([#42](https://github.com/cineko-org/client/issues/42)) ([46fae42](https://github.com/cineko-org/client/commit/46fae42b26a7c5cedbc7625c2dd909b8286ffcbe))

## [2.8.1](https://github.com/cineko-org/client/compare/v2.8.0...v2.8.1) (2026-08-24)


### Bug Fixes

* **release:** publish runtime artifacts on routed paths ([#37](https://github.com/cineko-org/client/issues/37)) ([c1645ba](https://github.com/cineko-org/client/commit/c1645ba9b91feae854bd47d47a97a0184f02c7ac))

## [2.8.0](https://github.com/cineko-org/client/compare/v2.7.4...v2.8.0) (2026-08-24)


### Features

* run Cineko entirely from the local Client ([#35](https://github.com/cineko-org/client/issues/35)) ([36c41a0](https://github.com/cineko-org/client/commit/36c41a02b770009bb6d9e7bb1cdf2d38eec691b2))

## [2.7.4](https://github.com/cineko-org/client/compare/v2.7.3...v2.7.4) (2026-08-22)


### Bug Fixes

* verify browser manifests semantically ([#33](https://github.com/cineko-org/client/issues/33)) ([3c7ed84](https://github.com/cineko-org/client/commit/3c7ed843a89edb60a8286037fe1dce9cd688ed22))

## [2.7.3](https://github.com/cineko-org/client/compare/v2.7.2...v2.7.3) (2026-08-22)


### Bug Fixes

* publish releases with typed contracts ([#31](https://github.com/cineko-org/client/issues/31)) ([26fa0aa](https://github.com/cineko-org/client/commit/26fa0aaccceae246d44ce2529cb2acecd82e0f2f))

## [2.7.2](https://github.com/cineko-org/client/compare/v2.7.1...v2.7.2) (2026-08-22)


### Bug Fixes

* harden live seat selection flow ([#29](https://github.com/cineko-org/client/issues/29)) ([31d836f](https://github.com/cineko-org/client/commit/31d836f78e5b39aba4577d853ba6909de1ffbc0a))

## [2.7.1](https://github.com/cineko-org/client/compare/v2.7.0...v2.7.1) (2026-08-22)


### Bug Fixes

* **release:** classify registry retry failures ([#27](https://github.com/cineko-org/client/issues/27)) ([9d3d3f4](https://github.com/cineko-org/client/commit/9d3d3f4a2b0ed653bda8b3e0b8594b7209fb439a))

## [2.7.0](https://github.com/cineko-org/client/compare/v2.6.0...v2.7.0) (2026-08-22)


### Features

* stream durable seat collection state ([#24](https://github.com/cineko-org/client/issues/24)) ([6aa027a](https://github.com/cineko-org/client/commit/6aa027ac6215ab9f703f2b780e1574fa85ec9c5b))


### Bug Fixes

* update strict contracts to v3.5.3 ([#26](https://github.com/cineko-org/client/issues/26)) ([25e5c41](https://github.com/cineko-org/client/commit/25e5c418038011b3df66fa8370ad59c1b53af78a))

## [2.6.0](https://github.com/cineko-org/client/compare/v2.5.6...v2.6.0) (2026-08-22)


### Features

* use generated protobuf contracts end to end ([#22](https://github.com/cineko-org/client/issues/22)) ([97660c8](https://github.com/cineko-org/client/commit/97660c8a73ba71c61ce3f20aeb2dbfbdc8f5590f))

## [2.5.6](https://github.com/cineko-org/client/compare/v2.5.5...v2.5.6) (2026-08-21)


### Bug Fixes

* resolve seat maps through Central ([#20](https://github.com/cineko-org/client/issues/20)) ([73749be](https://github.com/cineko-org/client/commit/73749be5e0cc6eae18ec276edf492ae75a457593))

## [2.5.5](https://github.com/cineko-org/client/compare/v2.5.4...v2.5.5) (2026-08-21)


### Bug Fixes

* **presets:** preserve theater selection ([#18](https://github.com/cineko-org/client/issues/18)) ([ccd23e0](https://github.com/cineko-org/client/commit/ccd23e0428973ef6b034d7e56d8d853d885c5780))

## [2.5.4](https://github.com/cineko-org/client/compare/v2.5.3...v2.5.4) (2026-08-20)


### Bug Fixes

* **auth:** preserve manual CGV sessions ([#15](https://github.com/cineko-org/client/issues/15)) ([f569a72](https://github.com/cineko-org/client/commit/f569a72a0741934844ef91fd4de10caa6200e15c))
* **ci:** validate release metadata without rebuilds ([#17](https://github.com/cineko-org/client/issues/17)) ([0de3b51](https://github.com/cineko-org/client/commit/0de3b51243327d7680e5b3dedca4de5274439724))

## [2.5.3](https://github.com/cineko-org/client/compare/v2.5.2...v2.5.3) (2026-08-20)


### Bug Fixes

* **release:** sign and notarize macOS Client ([#13](https://github.com/cineko-org/client/issues/13)) ([08314a7](https://github.com/cineko-org/client/commit/08314a75eee8e26b9e02c3505d678c60243e3834))

## [2.5.2](https://github.com/cineko-org/client/compare/v2.5.1...v2.5.2) (2026-08-20)


### Bug Fixes

* restore responsive Client shell styles ([#11](https://github.com/cineko-org/client/issues/11)) ([6851ce0](https://github.com/cineko-org/client/commit/6851ce03a12890d8683d9e9bf6cfde98a34c92d7))

## [2.5.1](https://github.com/cineko-org/client/compare/v2.5.0...v2.5.1) (2026-08-20)


### Bug Fixes

* stabilize Client shell breakpoints ([#9](https://github.com/cineko-org/client/issues/9)) ([7cbf9fa](https://github.com/cineko-org/client/commit/7cbf9fa1da62d44824a73f589e9bae9c221856da))

## [2.5.0](https://github.com/cineko-org/client/compare/v2.4.0...v2.5.0) (2026-08-20)


### Features

* ship catalog experience and direct client networking ([#8](https://github.com/cineko-org/client/issues/8)) ([2e267fb](https://github.com/cineko-org/client/commit/2e267fb18ab90db71602ec7af738e30e6d50189b))


### Bug Fixes

* **release:** publish locked browser runtime ([#7](https://github.com/cineko-org/client/issues/7)) ([5df7c10](https://github.com/cineko-org/client/commit/5df7c10389c81c79b09a9328ac5ed55d7741b1ac))
* **release:** publish locked Playwright runtime ([#5](https://github.com/cineko-org/client/issues/5)) ([725893e](https://github.com/cineko-org/client/commit/725893eadc8dc30ce5bfd8ec068597ca6b5cb240))

## [2.4.0](https://github.com/cineko-org/client/compare/v2.3.0...v2.4.0) (2026-08-20)


### Features

* **client:** separate desktop domain lifecycle ([#3](https://github.com/cineko-org/client/issues/3)) ([81c0ee6](https://github.com/cineko-org/client/commit/81c0ee69bf3e9481f7849eb43bd4f9fc525da814))

## [2.3.0](https://github.com/cineko-org/client/compare/v2.2.2...v2.3.0) (2026-08-19)


### Features

* **release:** publish portable Client releases ([#1](https://github.com/cineko-org/client/issues/1)) ([57abf4b](https://github.com/cineko-org/client/commit/57abf4b0c131891819bfd1eae101227c6f5f6742))
