local down = false

local function send(kind)
    local p = mp.get_property_native("mouse-pos")
    local d = mp.get_property_native("osd-dimensions")
    if not p or not d then
        return
    end
    local vw = (d.w or 0) - (d.ml or 0) - (d.mr or 0)
    local vh = (d.h or 0) - (d.mt or 0) - (d.mb or 0)
    if vw < 1 then vw = 1 end
    if vh < 1 then vh = 1 end
    mp.commandv("script-message", "muxer-mouse", kind,
        tostring(p.x or 0), tostring(p.y or 0),
        tostring(d.ml or 0), tostring(d.mt or 0),
        tostring(vw), tostring(vh))
end

mp.add_key_binding("MBTN_LEFT", "muxerleft", function(e)
    if e.event == "down" then
        down = true
        send("down")
    elseif e.event == "up" then
        down = false
        send("up")
    end
end, {complex = true})

mp.observe_property("mouse-pos", "native", function()
    if down then
        send("move")
    end
end)
