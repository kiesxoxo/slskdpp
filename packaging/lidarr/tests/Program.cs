using System;
using NzbDrone.Plugin.Slskd.Helpers;

var release = ReleaseIdentifier.ForRelease("peer", @"Music\Album");
var key = ReleaseIdentifier.ForDownload(release, 1);
var first = ReleaseIdentifier.NewAttempt(key);
var second = ReleaseIdentifier.NewAttempt(key);
if (first == second || !ReleaseIdentifier.IsAttempt(key, first) ||
    !ReleaseIdentifier.IsAttempt(key, second) || !ReleaseIdentifier.IsAttempt(key, key))
{
    throw new Exception("Completed attempts need distinct IDs while live and legacy IDs remain recognizable.");
}

foreach (var foreign in new[] { null, "", key + ".bad", first + "/CD2",
                               ReleaseIdentifier.NewAttempt(ReleaseIdentifier.ForDownload(release, 10)) })
{
    if (ReleaseIdentifier.IsAttempt(key, foreign))
    {
        throw new Exception("Unrelated transfer matched: " + foreign);
    }
}
