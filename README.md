<img src="images/history.png" alt="History icon" width="96" align="right">

# mos-history

History graphs for [MOS](https://docs.mos-official.net/), the Modular Operating System for NAS and homelab servers: CPU load, memory, network, temperature, voltage, fan speed, UPS and pool usage over time. A plugin that remembers the readings of the server and draws them over 1 hour, 24 hours, 7 days or 30 days, on its own page and on a Dashboard card.

## Why this plugin

MOS 0.6.4 draws processor load and network traffic while the Dashboard is open, and keeps no history of temperatures, UPS values or pool use. If the server ran hot last night, there is nothing to look at in the morning. The usual answer is a monitoring stack with its own database, which is a lot to run for one server.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-1-dark.png">
  <img src="images/screenshot-1.png" alt="Graphs of a day of readings, with limit lines and gaps">
</picture>

A day of readings, with limits and gaps (made-up data).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-2-dark.png">
  <img src="images/screenshot-2.png" alt="Dashboard card with four small graphs">
</picture>

The card on the Dashboard (made-up data).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-3-dark.png">
  <img src="images/screenshot-3.png" alt="Settings: the folder, the save interval and the card">
</picture>

Where the history is kept and what the card shows (made-up data).

## Install

Open Settings, System Configuration, MOS Hub Settings and add [mos-templates](https://github.com/luuvasara/mos-templates), the list of our plugins and app templates: `https://github.com/luuvasara/mos-templates`. Then install "History" from the hub.

To build the package yourself: `./build.sh` (needs git and Docker) writes `dist/history-*.deb`.

## Use

1. Open History. Readings start within 15 seconds of the install.
2. Pick a period, then "Choose readings" (up to 8 at once). Each graph says its lowest, average and highest value. Point at it, or move with the arrow keys, to read a moment; "Show as table" gives the same as text.
3. To keep the history over restarts, give a folder on a pool, ex. `/mnt/cache/history`.
4. For the Dashboard, add the card with the settings button of the Dashboard. It shows up to 4 readings you tick on the History page.

## What is kept

| Period | One point for | Kept |
|---|---|---|
| 1 hour | 15 seconds | 240 points |
| 24 hours | 2 minutes | 720 points |
| 7 days | 15 minutes | 672 points |
| 30 days | 1 hour | 720 points |

Each point is the lowest, average and highest reading of its time. The sizes are fixed: about 57 KB of memory for each reading (this run's and the saved one) and at most 256 readings, under 20 MB.

- Without a folder (default) nothing is written anywhere; a restart or power cut loses the history.
- With a folder, one file (`mos-history.bin`) is written every 60 minutes by default (5 to 1440), and when the plugin is stopped or updated. A power cut loses at most that interval (more while a save waits for a disk, see below). A restart or shutdown of the server can lose up to one interval too: "Save the history now" writes it before a planned one.
- The MOS USB stick is written only when you change a setting.
- A time without readings (server off, sensor or pool gone) is an empty space in the graph, never a line across or a zero. A renamed or removed sensor keeps its old history under its name.
- Sensor readings are kept as the sensor gives them. The name, unit and scaling from MOS's sensor settings are applied when they are shown, so changing them changes the whole graph alike and never mixes values.

## Sleeping disks

Reading does not touch disks: processor, memory, network and sensor values come from the kernel and from `sensors` (never for disk chips), UPS values from the UPS server, pool usage only for pools that are mounted. Disk temperatures, NVMe included, are not read: reading one sends a command to the drive (also when MOS's sensor settings name it).

Saving writes to the pool you chose. Before a timed save (and before the saved history is read), every hard disk under the folder is asked for its power state (`hdparm -C`, which does not spin a disk up; checked on one sleeping SATA disk on one controller, which it neither woke nor counted as use):

| The disk says | What happens |
|---|---|
| awake | saved on time |
| asleep | the save waits until it is awake |
| nothing, or an answer with an error beside it (many USB and SAS disks) | saved when the kernel's counters (`/proc/diskstats`) show the disk in use, at the latest 24 hours after it began to wait |

A disk that says it sleeps but has been used by others since the last look is awake. The plugin's own reading and writing is not counted as use, so it does not keep a disk awake. In a pool of several disks every one has to pass. For 90 seconds after a save, ex. the one at an update, the history is read again without asking. "Save the history now" and stopping or updating the plugin write at once and may wake a disk. "Save even if a disk sleeps" makes timed saves do the same. SSDs are not asked. When the disks under a folder cannot be determined, this holds for all hard disks.

Looking after the file:

- A save that does not come back (a dead pool) does not stop the readings; the page says since when, and the plugin can still be stopped or removed.
- A server whose clock is wrong: nothing is read or written while the clock is before 2026. A saved history dated more than a day ahead is waited with for 15 minutes, then set aside as `mos-history.bin.future`. A write that would leave out most of the saved history as too old keeps the file as `mos-history.bin.old`.
- A file from a newer version of the plugin is left alone, and nothing is saved over it.
- Another folder: what is in memory goes there; if it already has a history, the two are put together.
- Folders made on the way to the history folder get the owner and mode of the folder above; the history folder itself is for root alone.
- Values that another program hands to MOS in a file are a gap when the file is older than 5 minutes.

## Limits

- No alerts; [Server Checkup](https://github.com/luuvasara/mos-server-checkup) does those.
- Nothing older than 30 days, and no export.
- Temperature, voltage and fan readings are those the kernel and `sensors` know on your board; names and scaling set in MOS's sensor settings are used. A sensor you have not named gets a readable name, ex. "Processor temperature", "Processor core 0" or the board's own label such as "+12V"; its full source name is in the help next to the graph.
- A mergerfs pool whose disks do not tell their power state: a timed save needs all of those disks in use between the same two looks, 15 seconds apart. Saves can then be a day apart, a power cut can lose that much, and the saved history can take that long to appear after a start. A folder on an SSD pool avoids this.
- Not tested with real USB or SAS disks.
- The arm64 package is built and has not been tried on arm64 hardware.

## Tests

- `./test.sh`: unit tests of the program and the page.
- `tests/run.sh`: the built package on MOS's own root file system in a throwaway container, with stand-ins for the UPS server and sensors (image: `tests/mos-image.sh`).

## Licence

GPL-2.0, see [LICENSE](LICENSE).
