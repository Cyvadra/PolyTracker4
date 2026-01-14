#!/usr/bin/env python3
"""
Backtest trading strategies on Polymarket monitor snapshots (SQLite).

Requirements implemented from user notes:
- All threshold parameters are defined uniformly in the file header for easy modification/backtesting.
- All judgment conditions are defined as independent functions for combined calls.
- Command-line log specifies the specific reason for opening/closing a position.
- Define vwsharpe_diff = vwsharpe_up - vwsharpe_down

Data query:
select created_at, slug_name, price_up, price_down, vw_sharpe_up, vw_sharpe_down
from market_snapshots
order by created_at asc;
"""

from __future__ import annotations

import argparse
import csv
import dataclasses
import json
import itertools
import math
import os
import re
import sqlite3
import sys
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from typing import Any, Dict, Iterable, List, Optional, Tuple


# =========================
# Config (edit here)
# =========================

# Paths
DEFAULT_DB_PATH = "monitor.sqlite"
OUTPUT_DIR = "output"

# Backtest account
INITIAL_CASH_USD = 100.0
POSITION_NOTIONAL_USD = 10.0  # fixed spend per position (premium paid)
SLIPPAGE = 0.0  # applies on both open and close

# Data hygiene
IGNORE_IF_PRICE_ZERO_OR_NAN = True
IGNORE_IF_VWSHARPE_NAN = True

# Open thresholds
ENABLE_RULE_CROSS = False
OPEN_DIFF_CROSS = 0.9  # crossing threshold
OPEN_PRICE_MIN_1 = 0.4
OPEN_PRICE_MAX_1 = 0.8

ENABLE_RULE_EXTREME = True
OPEN_DIFF_EXTREME = 0.9
OPEN_DIFF_BASE=0.9
OPEN_PRICE_MIN_2 = 0.01
OPEN_PRICE_MAX_2 = 0.9

ENABLE_RULE_CHEAP = True
OPEN_VWSHARPE_THRED_CHEAP = 1.5
OPEN_PRICE_MIN_3 = 0.01
OPEN_PRICE_MAX_3 = 0.05

ENABLE_RULE_VWSHARPE_JUMP = False
OPEN_VWSHARPE_JUMP_DIFF_MIN = 0.5
OPEN_VWSHARPE_JUMP_MIN = 0.2  # vw_sharpe_side_current - vw_sharpe_side_prev > this
OPEN_PRICE_MIN_4 = 0.1
OPEN_PRICE_MAX_4 = 0.52
OPEN_SECONDS_BEFORE_EXPIRY = 240  # don't open if less than this many seconds to expiry

# Close thresholds
ENABLE_RULE_CLOSE_DIFF_FLIP = False
CLOSE_DIFF_FLIP = 0.05  # if diff crosses against your side (strict sign check around 0)
CLOSE_SIDE_VWSHARPE_DROP_FRAC = 0.2  # 100*this% drop vs open vw_sharpe on holding side
CLOSE_SECONDS_BEFORE_EXPIRY = 100

# Plotting
PLOT_DPI = 160


# =========================
# Types
# =========================


@dataclass(frozen=True)
class Snapshot:
    created_at: datetime
    slug_name: str
    price_up: float
    price_down: float
    vw_sharpe_up: float
    vw_sharpe_down: float

    @property
    def vwsharpe_diff(self) -> float:
        return self.vw_sharpe_up - self.vw_sharpe_down


@dataclass
class Position:
    side: str  # "UP" or "DOWN"
    slug_name: str
    opened_at: datetime
    open_fill_price: float  # includes slippage
    open_mark_price: float  # raw market price at open
    qty: float
    open_vw_sharpe_up: float
    open_vw_sharpe_down: float
    open_vwsharpe_diff: float
    open_reason: str


@dataclass
class Trade:
    side: str
    slug_name: str
    opened_at: str
    closed_at: str
    open_mark_price: float
    open_fill_price: float
    close_mark_price: float
    close_fill_price: float
    qty: float
    notional_spent: float
    proceeds: float
    pnl: float
    open_vw_sharpe_up: float
    open_vw_sharpe_down: float
    open_vwsharpe_diff: float
    close_vw_sharpe_up: float
    close_vw_sharpe_down: float
    close_vwsharpe_diff: float
    open_reason: str
    close_reason: str


# =========================
# Utils (parsing & hygiene)
# =========================


_TZ_FIX_RE = re.compile(
    r"^(?P<prefix>\d{4}-\d{2}-\d{2})[ T](?P<time>\d{2}:\d{2}:\d{2})(?P<frac>\.\d+)?(?P<tz>[+-]\d{2}:\d{2}|Z)?$"
)


def parse_created_at(value: str) -> datetime:
    """
    Robust ISO-ish parser:
    - Accepts 'YYYY-MM-DD HH:MM:SS.fffffffff+09:00' (nanoseconds)
    - Truncates fractional seconds to microseconds
    - Returns timezone-aware datetime when tz is present; otherwise naive
    """
    s = value.strip()
    m = _TZ_FIX_RE.match(s)
    if not m:
        # last resort: try a direct parse (may fail)
        return datetime.fromisoformat(s.replace(" ", "T"))

    prefix = m.group("prefix")
    t = m.group("time")
    frac = m.group("frac") or ""
    tz = m.group("tz") or ""
    if tz == "Z":
        tz = "+00:00"

    if frac:
        digits = frac[1:]
        if len(digits) > 6:
            digits = digits[:6]
        frac = "." + digits

    iso = f"{prefix}T{t}{frac}{tz}"
    return datetime.fromisoformat(iso)


_SLUG_RE = re.compile(r".*-(?P<mins>\d+)m-(?P<epoch>\d+)$")
_EPOCH_FALLBACK_RE = re.compile(r".*-(?P<epoch>\d+)$")


def parse_event_end_time(slug_name: str) -> Optional[datetime]:
    """
    End time = timestamp in slug + duration minutes (e.g., '-15m-<epoch>').
    Returns aware UTC datetime.
    """
    s = slug_name.strip()
    m = _SLUG_RE.match(s)
    if m:
        mins = int(m.group("mins"))
        epoch = int(m.group("epoch"))
        return datetime.fromtimestamp(epoch + mins * 60, tz=timezone.utc)

    m2 = _EPOCH_FALLBACK_RE.match(s)
    if m2:
        epoch = int(m2.group("epoch"))
        # default 15m if not encoded
        return datetime.fromtimestamp(epoch + 15 * 60, tz=timezone.utc)

    return None


def is_nan(x: Any) -> bool:
    try:
        return isinstance(x, float) and math.isnan(x)
    except Exception:
        return True


def is_valid_number(x: Any) -> bool:
    if x is None:
        return False
    try:
        xf = float(x)
    except Exception:
        return False
    return not math.isnan(xf) and math.isfinite(xf)


def is_valid_quote(price: float, vw_sharpe: float) -> bool:
    if not is_valid_number(price) or not is_valid_number(vw_sharpe):
        return False
    if IGNORE_IF_PRICE_ZERO_OR_NAN and price <= 0.0:
        return False
    if IGNORE_IF_VWSHARPE_NAN and is_nan(vw_sharpe):
        return False
    return True


# =========================
# Independent condition functions
# =========================


def cross_above(prev: Snapshot, curr: Snapshot, threshold: float) -> bool:
    return (prev.vwsharpe_diff <= threshold or prev.slug_name != curr.slug_name) and curr.vwsharpe_diff > threshold


def cross_below(prev: Snapshot, curr: Snapshot, threshold: float) -> bool:
    return (prev.vwsharpe_diff >= threshold or prev.slug_name != curr.slug_name) and curr.vwsharpe_diff < threshold


def open_rule_cross(snapshot_prev: Snapshot, snapshot_curr: Snapshot) -> Tuple[Optional[str], str]:
    """
    Rule:
    - If vwsharpe_diff crosses above +OPEN_DIFF_CROSS and OPEN_PRICE_MIN_1 <= price <= OPEN_PRICE_MAX_1 => open UP
    - If vwsharpe_diff crosses below -OPEN_DIFF_CROSS and OPEN_PRICE_MIN_1 <= price <= OPEN_PRICE_MAX_1 => open DOWN
    """
    prev_d = snapshot_prev.vwsharpe_diff
    curr_d = snapshot_curr.vwsharpe_diff

    if cross_above(snapshot_prev, snapshot_curr, OPEN_DIFF_CROSS) and OPEN_PRICE_MIN_1 <= snapshot_curr.price_up <= OPEN_PRICE_MAX_1:
        return "UP", (
            f"open_rule_cross: diff crossed above {OPEN_DIFF_CROSS:.2f} "
            f"(prev={prev_d:.3f} curr={curr_d:.3f}) and price_up={snapshot_curr.price_up:.3f} in [{OPEN_PRICE_MIN_1:.2f},{OPEN_PRICE_MAX_1:.2f}]"
        )

    if cross_below(snapshot_prev, snapshot_curr, -OPEN_DIFF_CROSS) and OPEN_PRICE_MIN_1 <= snapshot_curr.price_down <= OPEN_PRICE_MAX_1:
        return "DOWN", (
            f"open_rule_cross: diff crossed below {-OPEN_DIFF_CROSS:.2f} "
            f"(prev={prev_d:.3f} curr={curr_d:.3f}) and price_down={snapshot_curr.price_down:.3f} in [{OPEN_PRICE_MIN_1:.2f},{OPEN_PRICE_MAX_1:.2f}]"
        )

    return None, ""


def open_rule_extreme(snapshot_curr: Snapshot) -> Tuple[Optional[str], str]:
    """
    Rule:
    - If vwsharpe_diff >= OPEN_DIFF_EXTREME and OPEN_PRICE_MIN_2 <= price_up <= OPEN_PRICE_MAX_2 => open UP
    - If vwsharpe_diff <= -OPEN_DIFF_EXTREME and OPEN_PRICE_MIN_2 <= price_down <= OPEN_PRICE_MAX_2 => open DOWN
    """
    d = snapshot_curr.vwsharpe_diff
    sup = snapshot_curr.vw_sharpe_up
    sdown = snapshot_curr.vw_sharpe_down
    if sup > OPEN_DIFF_BASE and d >= OPEN_DIFF_EXTREME and OPEN_PRICE_MIN_2 <= snapshot_curr.price_up <= OPEN_PRICE_MAX_2:
        return "UP", (
            f"open_rule_extreme: diff={d:.3f}>= {OPEN_DIFF_EXTREME:.2f} and price_up={snapshot_curr.price_up:.3f} in [{OPEN_PRICE_MIN_2:.2f},{OPEN_PRICE_MAX_2:.2f}]"
        )
    if sdown < -OPEN_DIFF_BASE and d <= -OPEN_DIFF_EXTREME and OPEN_PRICE_MIN_2 <= snapshot_curr.price_down <= OPEN_PRICE_MAX_2:
        return "DOWN", (
            f"open_rule_extreme: diff={d:.3f}<= {-OPEN_DIFF_EXTREME:.2f} and price_down={snapshot_curr.price_down:.3f} in [{OPEN_PRICE_MIN_2:.2f},{OPEN_PRICE_MAX_2:.2f}]"
        )
    return None, ""


def open_rule_cheap(snapshot_curr: Snapshot) -> Tuple[Optional[str], str]:
    """
    Rule:
    - If vwsharpe up >= OPEN_VWSHARPE_THRED_CHEAP and OPEN_PRICE_MIN_3 <= price_up <= OPEN_PRICE_MAX_3 => open UP
    - If vwsharpe down <= -OPEN_VWSHARPE_THRED_CHEAP and OPEN_PRICE_MIN_3 <= price_down <= OPEN_PRICE_MAX_3 => open DOWN
    """
    sup = snapshot_curr.vw_sharpe_up
    sdown = snapshot_curr.vw_sharpe_down
    if sup > sdown and sup >= OPEN_VWSHARPE_THRED_CHEAP and OPEN_PRICE_MIN_3 <= snapshot_curr.price_up <= OPEN_PRICE_MAX_3:
        return "UP", (
            f"open_rule_cheap: sharpe={sup:.3f}>= {OPEN_VWSHARPE_THRED_CHEAP:.2f} and price_up={snapshot_curr.price_up:.3f} in [{OPEN_PRICE_MIN_3:.2f},{OPEN_PRICE_MAX_3:.2f}]"
        )
    if sdown > sup and sdown >= OPEN_VWSHARPE_THRED_CHEAP and OPEN_PRICE_MIN_3 <= snapshot_curr.price_down <= OPEN_PRICE_MAX_3:
        return "DOWN", (
            f"open_rule_cheap: sharpe={sdown:.3f}<= {-OPEN_VWSHARPE_THRED_CHEAP:.2f} and price_down={snapshot_curr.price_down:.3f} in [{OPEN_PRICE_MIN_3:.2f},{OPEN_PRICE_MAX_3:.2f}]"
        )
    return None, ""


def open_rule_vwsharpe_jump(snapshot_prev: Snapshot, snapshot_curr: Snapshot) -> Tuple[Optional[str], str]:
    """
    Rule:
    - If vwsharpe_diff >= OPEN_VWSHARPE_JUMP_DIFF_MIN and (vw_up_curr - vw_up_prev) > OPEN_VWSHARPE_JUMP_MIN
      and OPEN_PRICE_MIN_4 <= price_up <= OPEN_PRICE_MAX_4 => open UP
    - If vwsharpe_diff <= -OPEN_VWSHARPE_JUMP_DIFF_MIN and (vw_down_curr - vw_down_prev) > OPEN_VWSHARPE_JUMP_MIN
      and OPEN_PRICE_MIN_4 <= price_down <= OPEN_PRICE_MAX_4 => open DOWN
    """
    d = snapshot_curr.vwsharpe_diff
    up_jump = snapshot_curr.vw_sharpe_up - snapshot_prev.vw_sharpe_up
    down_jump = snapshot_curr.vw_sharpe_down - snapshot_prev.vw_sharpe_down

    if d >= OPEN_VWSHARPE_JUMP_DIFF_MIN and up_jump > OPEN_VWSHARPE_JUMP_MIN and OPEN_PRICE_MIN_4 <= snapshot_curr.price_up <= OPEN_PRICE_MAX_4:
        return "UP", (
            f"open_rule_vwsharpe_jump: diff={d:.3f}>= {OPEN_VWSHARPE_JUMP_DIFF_MIN:.2f} and "
            f"(vw_up jump={up_jump:.3f})> {OPEN_VWSHARPE_JUMP_MIN:.2f} and price_up={snapshot_curr.price_up:.3f} in [{OPEN_PRICE_MIN_4:.2f},{OPEN_PRICE_MAX_4:.2f}]"
        )
    if d <= -OPEN_VWSHARPE_JUMP_DIFF_MIN and down_jump > OPEN_VWSHARPE_JUMP_MIN and OPEN_PRICE_MIN_4 <= snapshot_curr.price_down <= OPEN_PRICE_MAX_4:
        return "DOWN", (
            f"open_rule_vwsharpe_jump: diff={d:.3f}<= {-OPEN_VWSHARPE_JUMP_DIFF_MIN:.2f} and "
            f"(vw_down jump={down_jump:.3f})> {OPEN_VWSHARPE_JUMP_MIN:.2f} and price_down={snapshot_curr.price_down:.3f} in [{OPEN_PRICE_MIN_4:.2f},{OPEN_PRICE_MAX_4:.2f}]"
        )
    return None, ""


def should_open_position(snapshot_prev: Snapshot, snapshot_curr: Snapshot) -> Tuple[Optional[str], str]:
    """
    Combine opening conditions (OR). Returns (side, reason) or (None, "").
    Each rule can be enabled/disabled via ENABLE_RULE_* switches.
    """
    # Ensure quotes are valid for the side we might open; rules will check relevant prices.
    if not (is_valid_quote(snapshot_curr.price_up, snapshot_curr.vw_sharpe_up) and is_valid_quote(snapshot_curr.price_down, snapshot_curr.vw_sharpe_down)):
        return None, "skip_open: invalid quote(s) (price==0/NaN or vw_sharpe NaN)"

    # Don't open if too close to expiry
    end_utc = parse_event_end_time(snapshot_curr.slug_name)
    if end_utc is not None:
        curr_utc = snapshot_curr.created_at.astimezone(timezone.utc) if snapshot_curr.created_at.tzinfo else snapshot_curr.created_at.replace(tzinfo=timezone.utc)
        if curr_utc >= end_utc - timedelta(seconds=OPEN_SECONDS_BEFORE_EXPIRY):
            secs_left = (end_utc - curr_utc).total_seconds()
            return None, f"skip_open_near_expiry: secs_left={secs_left:.1f} <= {OPEN_SECONDS_BEFORE_EXPIRY}"

    # Check each rule if enabled
    if ENABLE_RULE_CROSS:
        side, reason = open_rule_cross(snapshot_prev, snapshot_curr)
        if side:
            return side, reason

    if ENABLE_RULE_EXTREME:
        side, reason = open_rule_extreme(snapshot_curr)
        if side:
            return side, reason

    if ENABLE_RULE_CHEAP:
        side, reason = open_rule_cheap(snapshot_curr)
        if side:
            return side, reason

    if ENABLE_RULE_VWSHARPE_JUMP:
        side, reason = open_rule_vwsharpe_jump(snapshot_prev, snapshot_curr)
        if side:
            return side, reason

    return None, ""


def should_close_position(
    position: Position,
    snapshot_curr: Snapshot,
) -> Tuple[bool, str]:
    """
    Combine closing conditions (OR). Returns (should_close, reason).
    """
    d = snapshot_curr.vwsharpe_diff

    # 1) diff flips sign against side
    if ENABLE_RULE_CLOSE_DIFF_FLIP:
        if position.side == "UP" and d < abs(CLOSE_DIFF_FLIP):
            return True, f"close_rule_diff_flip: vwsharpe_diff={d:.3f} < {CLOSE_DIFF_FLIP:.2f} (UP held)"
        if position.side == "DOWN" and d > -abs(CLOSE_DIFF_FLIP):
            return True, f"close_rule_diff_flip: vwsharpe_diff={d:.3f} > {CLOSE_DIFF_FLIP:.2f} (DOWN held)"

    # 2) holding side vwsharpe drops > 20% vs open
    if position.side == "UP":
        base = position.open_vw_sharpe_up
        curr = snapshot_curr.vw_sharpe_up
        if is_valid_number(base) and base != 0.0 and is_valid_number(curr):
            frac = (curr - base) / base
            if frac < -CLOSE_SIDE_VWSHARPE_DROP_FRAC:
                return True, (
                    "close_rule_side_vwsharpe_drop: "
                    f"(vw_up_curr={curr:.3f} - vw_up_open={base:.3f})/vw_up_open={frac:.3f} < {-CLOSE_SIDE_VWSHARPE_DROP_FRAC:.2f}"
                )
    else:
        base = position.open_vw_sharpe_down
        curr = snapshot_curr.vw_sharpe_down
        if is_valid_number(base) and base != 0.0 and is_valid_number(curr):
            frac = (curr - base) / base
            if frac < -CLOSE_SIDE_VWSHARPE_DROP_FRAC:
                return True, (
                    "close_rule_side_vwsharpe_drop: "
                    f"(vw_down_curr={curr:.3f} - vw_down_open={base:.3f})/vw_down_open={frac:.3f} < {-CLOSE_SIDE_VWSHARPE_DROP_FRAC:.2f}"
                )

    # 3) close near expiry
    end_utc = parse_event_end_time(position.slug_name)
    if end_utc is not None:
        # snapshot_curr may have non-UTC tz; normalize to UTC for comparison
        curr_utc = snapshot_curr.created_at.astimezone(timezone.utc) if snapshot_curr.created_at.tzinfo else snapshot_curr.created_at.replace(tzinfo=timezone.utc)
        if curr_utc >= end_utc - timedelta(seconds=CLOSE_SECONDS_BEFORE_EXPIRY):
            secs_left = (end_utc - curr_utc).total_seconds()
            return True, f"close_rule_near_expiry: secs_left={secs_left:.1f} <= {CLOSE_SECONDS_BEFORE_EXPIRY}"

    return False, ""


# =========================
# Backtest engine
# =========================


def _safe_float(x: Any) -> float:
    try:
        return float(x)
    except Exception:
        return float("nan")


def fetch_snapshots(db_path: str) -> List[Snapshot]:
    con = sqlite3.connect(db_path)
    try:
        cur = con.cursor()
        cur.execute(
            """
            select created_at, slug_name, price_up, price_down, vw_sharpe_up, vw_sharpe_down
            from market_snapshots
            order by created_at asc
            """
        )
        rows = cur.fetchall()
    finally:
        con.close()

    out: List[Snapshot] = []
    for created_at, slug_name, price_up, price_down, vw_up, vw_down in rows:
        out.append(
            Snapshot(
                created_at=parse_created_at(str(created_at)),
                slug_name=str(slug_name),
                price_up=_safe_float(price_up),
                price_down=_safe_float(price_down),
                vw_sharpe_up=_safe_float(vw_up),
                vw_sharpe_down=_safe_float(vw_down),
            )
        )
    return out


def fill_buy_price(mark_price: float) -> float:
    if not is_valid_number(mark_price):
        return float("nan")
    return mark_price + SLIPPAGE


def fill_sell_price(mark_price: float) -> float:
    if not is_valid_number(mark_price):
        return 0.0
    return max(mark_price - SLIPPAGE, 0.0)


def get_mark_price(snapshot: Snapshot, side: str) -> float:
    return snapshot.price_up if side == "UP" else snapshot.price_down

def get_mark_price_end_of_event(snapshot: Snapshot, side: str) -> float:
    if side == "UP":
        if snapshot.price_up > 50:
            return snapshot.price_up
        else:
            return 0.0
    else:
        if snapshot.price_down > 50:
            return snapshot.price_down
        else:
            return 0.0

_SILENT_LOG = False


def log(msg: str) -> None:
    if not _SILENT_LOG:
        print(msg, flush=True)


def run_backtest(
    snapshots: List[Snapshot],
    *,
    initial_cash: float,
) -> Tuple[List[Trade], List[Dict[str, Any]], Dict[str, Any]]:
    cash = float(initial_cash)
    position: Optional[Position] = None
    trades: List[Trade] = []
    equity: List[Dict[str, Any]] = []

    if len(snapshots) < 2:
        return trades, equity, {"error": "not enough data"}

    prev = snapshots[0]
    equity.append(
        {
            "created_at": prev.created_at.isoformat(),
            "slug_name": prev.slug_name,
            "cash": cash,
            "nav": cash,
            "position_side": "",
        }
    )

    for i in range(1, len(snapshots)):
        curr = snapshots[i]

        # If slug changes while holding, close at the latest price of the current slug (prev snapshot).
        if position is not None and curr.slug_name != position.slug_name:
            close_at = prev
            mark = get_mark_price_end_of_event(close_at, position.side)
            close_fill = fill_sell_price(mark)
            proceeds = position.qty * close_fill
            cash += proceeds
            pnl = proceeds - POSITION_NOTIONAL_USD

            close_reason = f"close_rule_slug_changed: next_slug={curr.slug_name} (closing at last price of slug={position.slug_name})"

            trades.append(
                Trade(
                    side=position.side,
                    slug_name=position.slug_name,
                    opened_at=position.opened_at.isoformat(),
                    closed_at=close_at.created_at.isoformat(),
                    open_mark_price=position.open_mark_price,
                    open_fill_price=position.open_fill_price,
                    close_mark_price=float(mark) if is_valid_number(mark) else 0.0,
                    close_fill_price=float(close_fill),
                    qty=position.qty,
                    notional_spent=POSITION_NOTIONAL_USD,
                    proceeds=proceeds,
                    pnl=pnl,
                    open_vw_sharpe_up=position.open_vw_sharpe_up,
                    open_vw_sharpe_down=position.open_vw_sharpe_down,
                    open_vwsharpe_diff=position.open_vwsharpe_diff,
                    close_vw_sharpe_up=close_at.vw_sharpe_up,
                    close_vw_sharpe_down=close_at.vw_sharpe_down,
                    close_vwsharpe_diff=close_at.vwsharpe_diff,
                    open_reason=position.open_reason,
                    close_reason=close_reason,
                )
            )
            log(
                f"[CLOSE] {position.side} slug={position.slug_name} at={close_at.created_at.isoformat()} "
                f"mark={mark:.4f} fill={close_fill:.4f} pnl={pnl:+.4f} reason={close_reason}"
            )
            position = None

        # Decide close (if still holding and same slug)
        if position is not None:
            should_close, reason = should_close_position(position, curr)
            if should_close:
                mark = get_mark_price(curr, position.side)
                close_fill = fill_sell_price(mark)
                proceeds = position.qty * close_fill
                cash += proceeds
                pnl = proceeds - POSITION_NOTIONAL_USD

                trades.append(
                    Trade(
                        side=position.side,
                        slug_name=position.slug_name,
                        opened_at=position.opened_at.isoformat(),
                        closed_at=curr.created_at.isoformat(),
                        open_mark_price=position.open_mark_price,
                        open_fill_price=position.open_fill_price,
                        close_mark_price=float(mark) if is_valid_number(mark) else 0.0,
                        close_fill_price=float(close_fill),
                        qty=position.qty,
                        notional_spent=POSITION_NOTIONAL_USD,
                        proceeds=proceeds,
                        pnl=pnl,
                        open_vw_sharpe_up=position.open_vw_sharpe_up,
                        open_vw_sharpe_down=position.open_vw_sharpe_down,
                        open_vwsharpe_diff=position.open_vwsharpe_diff,
                        close_vw_sharpe_up=curr.vw_sharpe_up,
                        close_vw_sharpe_down=curr.vw_sharpe_down,
                        close_vwsharpe_diff=curr.vwsharpe_diff,
                        open_reason=position.open_reason,
                        close_reason=reason,
                    )
                )
                log(
                    f"[CLOSE] {position.side} slug={position.slug_name} at={curr.created_at.isoformat()} "
                    f"mark={mark:.4f} fill={close_fill:.4f} pnl={pnl:+.4f} reason={reason}"
                )
                position = None

        # Decide open (only if flat; no new positions before closing)
        if position is None:
            side, reason = should_open_position(prev, curr)
            if side in ("UP", "DOWN"):
                mark = get_mark_price(curr, side)
                # ignore trade if side quote invalid
                vw = curr.vw_sharpe_up if side == "UP" else curr.vw_sharpe_down
                if not is_valid_quote(mark, vw):
                    log(
                        f"[SKIP_OPEN] side={side} slug={curr.slug_name} at={curr.created_at.isoformat()} "
                        f"reason=invalid_quote mark={mark} vw={vw}"
                    )
                elif cash < POSITION_NOTIONAL_USD:
                    log(
                        f"[SKIP_OPEN] side={side} slug={curr.slug_name} at={curr.created_at.isoformat()} "
                        f"reason=insufficient_cash cash={cash:.2f} need={POSITION_NOTIONAL_USD:.2f}"
                    )
                else:
                    entry_fill = fill_buy_price(mark)
                    if not is_valid_number(entry_fill) or entry_fill <= 0.0:
                        log(
                            f"[SKIP_OPEN] side={side} slug={curr.slug_name} at={curr.created_at.isoformat()} "
                            f"reason=bad_entry_fill mark={mark} fill={entry_fill}"
                        )
                    else:
                        qty = POSITION_NOTIONAL_USD / entry_fill
                        cash -= POSITION_NOTIONAL_USD
                        position = Position(
                            side=side,
                            slug_name=curr.slug_name,
                            opened_at=curr.created_at,
                            open_fill_price=entry_fill,
                            open_mark_price=float(mark),
                            qty=float(qty),
                            open_vw_sharpe_up=curr.vw_sharpe_up,
                            open_vw_sharpe_down=curr.vw_sharpe_down,
                            open_vwsharpe_diff=curr.vwsharpe_diff,
                            open_reason=reason,
                        )
                        log(
                            f"[OPEN] {side} slug={curr.slug_name} at={curr.created_at.isoformat()} "
                            f"mark={mark:.4f} fill={entry_fill:.4f} qty={qty:.6f} "
                            f"vw_up={curr.vw_sharpe_up:.3f} vw_down={curr.vw_sharpe_down:.3f} diff={curr.vwsharpe_diff:.3f} "
                            f"reason={reason}"
                        )
            elif reason.startswith("skip_open:"):
                # only log explicit skip reasons when they matter (invalid quotes)
                log(f"[SKIP_OPEN] slug={curr.slug_name} at={curr.created_at.isoformat()} reason={reason}")

        equity.append(
            {
                "created_at": curr.created_at.isoformat(),
                "slug_name": curr.slug_name,
                "cash": cash,
                "nav": cash,  # unrealized PnL not considered
                "position_side": "" if position is None else position.side,
            }
        )

        prev = curr

    # If still holding at the end, close at last snapshot price (end-of-data).
    if position is not None:
        last = snapshots[-1]
        mark = get_mark_price(last, position.side)
        close_fill = fill_sell_price(mark)
        proceeds = position.qty * close_fill
        cash += proceeds
        pnl = proceeds - POSITION_NOTIONAL_USD
        close_reason = "close_rule_end_of_data"
        trades.append(
            Trade(
                side=position.side,
                slug_name=position.slug_name,
                opened_at=position.opened_at.isoformat(),
                closed_at=last.created_at.isoformat(),
                open_mark_price=position.open_mark_price,
                open_fill_price=position.open_fill_price,
                close_mark_price=float(mark) if is_valid_number(mark) else 0.0,
                close_fill_price=float(close_fill),
                qty=position.qty,
                notional_spent=POSITION_NOTIONAL_USD,
                proceeds=proceeds,
                pnl=pnl,
                open_vw_sharpe_up=position.open_vw_sharpe_up,
                open_vw_sharpe_down=position.open_vw_sharpe_down,
                open_vwsharpe_diff=position.open_vwsharpe_diff,
                close_vw_sharpe_up=last.vw_sharpe_up,
                close_vw_sharpe_down=last.vw_sharpe_down,
                close_vwsharpe_diff=last.vwsharpe_diff,
                open_reason=position.open_reason,
                close_reason=close_reason,
            )
        )
        log(
            f"[CLOSE] {position.side} slug={position.slug_name} at={last.created_at.isoformat()} "
            f"mark={mark:.4f} fill={close_fill:.4f} pnl={pnl:+.4f} reason={close_reason}"
        )
        position = None

    summary = summarize(trades=trades, equity=equity)
    return trades, equity, summary


def summarize(*, trades: List[Trade], equity: List[Dict[str, Any]]) -> Dict[str, Any]:
    navs = [float(e["nav"]) for e in equity if is_valid_number(e.get("nav"))]
    start_nav = navs[0] if navs else float("nan")
    end_nav = navs[-1] if navs else float("nan")

    pnls = [t.pnl for t in trades]
    wins = [p for p in pnls if p > 0]
    losses = [p for p in pnls if p <= 0]

    # max drawdown on nav series
    peak = -float("inf")
    max_dd = 0.0
    for v in navs:
        peak = max(peak, v)
        if peak > 0:
            dd = (v - peak) / peak
            max_dd = min(max_dd, dd)

    # pnl statistics
    pnl_std = 0.0
    if len(pnls) > 0:
        avg_pnl = sum(pnls) / len(pnls)
        var_pnl = sum((x - avg_pnl) ** 2 for x in pnls) / len(pnls)
        pnl_std = math.sqrt(var_pnl)

    total_pnl = sum(pnls) if trades else 0.0

    return {
        "trades": len(trades),
        "wins": len(wins),
        "losses": len(losses),
        "win_rate": (len(wins) / len(trades)) if trades else 0.0,
        "total_pnl": total_pnl,
        "avg_pnl": (total_pnl / len(pnls)) if pnls else 0.0,
        "start_nav": start_nav,
        "end_nav": end_nav,
        "return_pct": ((end_nav - start_nav) / start_nav) if (is_valid_number(start_nav) and start_nav != 0) else float("nan"),
        "max_drawdown_pct": max_dd,
        "pnl_over_std": (total_pnl / pnl_std) if pnl_std > 0 else 0.0,
    }


# =========================
# Output (CSV/plots)
# =========================


def ensure_dir(path: str) -> None:
    os.makedirs(path, exist_ok=True)


def write_trades_csv(path: str, trades: List[Trade]) -> None:
    ensure_dir(os.path.dirname(path) or ".")
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=[field.name for field in dataclasses.fields(Trade)])
        w.writeheader()
        for t in trades:
            w.writerow(dataclasses.asdict(t))


def write_equity_csv(path: str, equity: List[Dict[str, Any]]) -> None:
    ensure_dir(os.path.dirname(path) or ".")
    if not equity:
        return
    keys = list(equity[0].keys())
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=keys)
        w.writeheader()
        for row in equity:
            w.writerow(row)


def write_summary_json(path: str, summary: Dict[str, Any]) -> None:
    ensure_dir(os.path.dirname(path) or ".")
    with open(path, "w") as f:
        json.dump(summary, f, indent=2, sort_keys=True)


def plot_results(output_dir: str, equity: List[Dict[str, Any]], trades: List[Trade]) -> None:
    try:
        import matplotlib.pyplot as plt  # type: ignore
    except Exception as e:
        log(f"[PLOT] matplotlib not available; skipping plots. error={e}")
        return

    if not equity:
        return

    # build series
    ts = [e["created_at"] for e in equity]
    nav = [float(e["nav"]) for e in equity]

    # equity curve
    fig = plt.figure(figsize=(11, 4.5), dpi=PLOT_DPI)
    ax = fig.add_subplot(1, 1, 1)
    ax.plot(nav, linewidth=1.3)
    ax.set_title("Equity Curve (NAV, realized-only)")
    ax.set_xlabel("tick")
    ax.set_ylabel("USD")
    ax.grid(True, alpha=0.25)
    fig.tight_layout()
    fig.savefig(os.path.join(output_dir, "equity_curve.png"))
    plt.close(fig)

    # drawdown
    peak = -float("inf")
    dd = []
    for v in nav:
        peak = max(peak, v)
        dd.append((v - peak) / peak if peak > 0 else 0.0)

    fig = plt.figure(figsize=(11, 3.8), dpi=PLOT_DPI)
    ax = fig.add_subplot(1, 1, 1)
    ax.plot(dd, linewidth=1.2, color="#b00020")
    ax.set_title("Drawdown (NAV)")
    ax.set_xlabel("tick")
    ax.set_ylabel("drawdown")
    ax.grid(True, alpha=0.25)
    fig.tight_layout()
    fig.savefig(os.path.join(output_dir, "drawdown.png"))
    plt.close(fig)

    # pnl histogram
    pnls = [t.pnl for t in trades]
    if pnls:
        fig = plt.figure(figsize=(8.5, 4.0), dpi=PLOT_DPI)
        ax = fig.add_subplot(1, 1, 1)
        ax.hist(pnls, bins=40, color="#2a6fdb", alpha=0.85)
        ax.set_title("Trade PnL distribution (realized)")
        ax.set_xlabel("pnl (USD)")
        ax.set_ylabel("count")
        ax.grid(True, alpha=0.25)
        fig.tight_layout()
        fig.savefig(os.path.join(output_dir, "pnl_hist.png"))
        plt.close(fig)


# =========================
# CLI
# =========================


def optimize_rules(snapshots: List[Snapshot], initial_cash: float):
    """
    Separately test four rules for best params by grid searching.
    Uses pnl_over_std as the primary metric.
    """
    global _SILENT_LOG
    global ENABLE_RULE_CROSS, ENABLE_RULE_EXTREME, ENABLE_RULE_CHEAP, ENABLE_RULE_VWSHARPE_JUMP
    global OPEN_DIFF_CROSS, OPEN_PRICE_MIN_1, OPEN_PRICE_MAX_1
    global OPEN_DIFF_EXTREME, OPEN_DIFF_BASE, OPEN_PRICE_MIN_2, OPEN_PRICE_MAX_2
    global OPEN_VWSHARPE_THRED_CHEAP, OPEN_PRICE_MIN_3, OPEN_PRICE_MAX_3
    global OPEN_VWSHARPE_JUMP_DIFF_MIN, OPEN_VWSHARPE_JUMP_MIN, OPEN_PRICE_MIN_4, OPEN_PRICE_MAX_4
    global CLOSE_SIDE_VWSHARPE_DROP_FRAC

    rules_to_test = [
        ("CROSS", "ENABLE_RULE_CROSS"),
        ("EXTREME", "ENABLE_RULE_EXTREME"),
        ("CHEAP", "ENABLE_RULE_CHEAP"),
        ("JUMP", "ENABLE_RULE_VWSHARPE_JUMP"),
    ]

    all_best = {}

    for rule_name, rule_toggle in rules_to_test:
        print(f"\n>>> Optimizing Rule: {rule_name} <<<", flush=True)
        best_score = -float("inf")
        best_params = {}

        # Reset all rules to False, enable only current
        ENABLE_RULE_CROSS = False
        ENABLE_RULE_EXTREME = False
        ENABLE_RULE_CHEAP = False
        ENABLE_RULE_VWSHARPE_JUMP = False
        globals()[rule_toggle] = True

        # Define grid
        if rule_name == "CROSS":
            grid = {
                "OPEN_DIFF_CROSS": [0.5, 0.7, 0.9, 1.1, 1.3],
                "OPEN_PRICE_MIN_1": [0.1, 0.3, 0.5],
                "OPEN_PRICE_MAX_1": [0.7, 0.8, 0.9],
            }
        elif rule_name == "EXTREME":
            grid = {
                "OPEN_DIFF_EXTREME": [0.5, 0.7, 0.9, 1.1, 1.3],
                "OPEN_DIFF_BASE": [0.5, 0.7, 0.9, 1.1, 1.3],
                "OPEN_PRICE_MIN_2": [0.01, 0.05, 0.1],
                "OPEN_PRICE_MAX_2": [0.85, 0.9, 0.95],
            }
        elif rule_name == "CHEAP":
            grid = {
                "OPEN_VWSHARPE_THRED_CHEAP": [1.0, 1.5, 2.0, 2.5, 3.0],
                "OPEN_PRICE_MIN_3": [0.01, 0.03, 0.05],
                "OPEN_PRICE_MAX_3": [0.05, 0.1, 0.2],
            }
        else:  # JUMP
            grid = {
                "OPEN_VWSHARPE_JUMP_DIFF_MIN": [0.3, 0.5, 0.7, 0.9],
                "OPEN_VWSHARPE_JUMP_MIN": [0.1, 0.2, 0.3, 0.4],
                "OPEN_PRICE_MIN_4": [0.05, 0.1, 0.2],
                "OPEN_PRICE_MAX_4": [0.4, 0.5, 0.6],
            }

        # Add common close optimization
        grid["CLOSE_SIDE_VWSHARPE_DROP_FRAC"] = [0.1, 0.2, 0.3]

        keys = list(grid.keys())
        values = list(grid.values())
        combinations = list(itertools.product(*values))

        _SILENT_LOG = True
        for i, combo in enumerate(combinations):
            params = dict(zip(keys, combo))
            for k, v in params.items():
                globals()[k] = v

            _, _, summary = run_backtest(snapshots, initial_cash=initial_cash)
            
            # Use pnl_over_std, but require a minimum number of trades
            score = summary.get("pnl_over_std", 0.0)
            trades_count = summary.get("trades", 0)
            
            if trades_count >= 5 and score > best_score:
                best_score = score
                best_params = {**params, "summary": summary}
            
            if (i + 1) % 50 == 0:
                print(f"  Progress: {i+1}/{len(combinations)}...", flush=True)

        _SILENT_LOG = False
        if best_params:
            print(f"  BEST {rule_name}: score={best_score:.4f} trades={best_params['summary']['trades']}")
            print(f"  Params: { {k:v for k,v in best_params.items() if k != 'summary'} }")
            all_best[rule_name] = best_params
        else:
            print(f"  No valid params found for {rule_name} (min 5 trades required)")

    print("\n" + "="*40)
    print("FINAL OPTIMIZATION SUMMARY")
    print("="*40)
    for rule, data in all_best.items():
        s = data["summary"]
        print(f"Rule {rule:8s}: score={data['summary']['pnl_over_std']:.4f}, trades={s['trades']}, win_rate={s['win_rate']:.2%}, total_pnl={s['total_pnl']:.2f}")
    print("="*40)


def main(argv: Optional[List[str]] = None) -> int:
    p = argparse.ArgumentParser(description="Backtest monitor.sqlite snapshots with vwsharpe-based rules.")
    p.add_argument("--db", default=DEFAULT_DB_PATH, help="Path to monitor.sqlite (default: monitor.sqlite)")
    p.add_argument("--out", default=OUTPUT_DIR, help="Output directory (default: output)")
    p.add_argument("--cash", type=float, default=INITIAL_CASH_USD, help="Initial cash (USD)")
    p.add_argument("--optimize", action="store_true", help="Run parameter optimization for each rule")
    args = p.parse_args(argv)

    db_path = os.path.abspath(args.db)
    out_dir = os.path.abspath(args.out)
    ensure_dir(out_dir)

    log(f"[INFO] db={db_path}")
    log(f"[INFO] out={out_dir}")

    if not os.path.exists(db_path):
        log(f"[ERROR] DB not found: {db_path}")
        return 2

    snapshots = fetch_snapshots(db_path)
    log(f"[INFO] snapshots={len(snapshots)}")
    if snapshots:
        log(f"[INFO] first={snapshots[0].created_at.isoformat()} slug={snapshots[0].slug_name}")
        log(f"[INFO] last ={snapshots[-1].created_at.isoformat()} slug={snapshots[-1].slug_name}")

    if args.optimize:
        optimize_rules(snapshots, initial_cash=float(args.cash))
        return 0

    trades, equity, summary = run_backtest(snapshots, initial_cash=float(args.cash))

    trades_csv = os.path.join(out_dir, "trades.csv")
    equity_csv = os.path.join(out_dir, "equity_curve.csv")
    summary_json = os.path.join(out_dir, "summary.json")

    write_trades_csv(trades_csv, trades)
    write_equity_csv(equity_csv, equity)
    write_summary_json(summary_json, summary)
    plot_results(out_dir, equity, trades)

    log(f"[RESULT] {json.dumps(summary, indent=2, sort_keys=True)}")
    log(f"[SAVED] trades={trades_csv}")
    log(f"[SAVED] equity={equity_csv}")
    log(f"[SAVED] summary={summary_json}")
    log(f"[SAVED] plots={os.path.join(out_dir, 'equity_curve.png')} (and drawdown/pnl_hist if matplotlib)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

