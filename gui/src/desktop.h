#pragma once

#include <QString>
#include <QUrl>

// Whether the program runs in this desktop, by its name in XDG_CURRENT_DESKTOP.
inline bool isDesktop(QLatin1StringView name)
{
    return qEnvironmentVariable("XDG_CURRENT_DESKTOP").split(u':').contains(name);
}

// Empty when it isn't the address of a web page.
inline QUrl webUrl(const QString &address)
{
    const QUrl url(address, QUrl::StrictMode);
    const bool isWeb = url.scheme() == u"http" || url.scheme() == u"https";
    return isWeb && !url.host().isEmpty() ? url : QUrl();
}
