#pragma once

#include <QString>
#include <QStringList>

// Whether the program runs in this desktop, by its name in XDG_CURRENT_DESKTOP.
inline bool isDesktop(QLatin1StringView name)
{
    return qEnvironmentVariable("XDG_CURRENT_DESKTOP").split(u':').contains(name);
}
