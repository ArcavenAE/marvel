-- Makes one simulator stand-in go quiet: after ten ticks the hook holds the
-- simulator's loop, for at most 150 seconds, so it reports nothing more.
function on_tick(pct, tick)
  if tick >= 10 then
    local t = os.time()
    while os.time() - t < 150 do end
  end
end
