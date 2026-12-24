#pragma once

#include <QString>
#include <QUrl>

// Empty when it isn't the address of a web page.
inline QUrl webUrl(const QString &address)
{
    const QUrl url(address, QUrl::StrictMode);
    const bool isWeb = url.scheme() == u"http" || url.scheme() == u"https";
    return isWeb && !url.host().isEmpty() ? url : QUrl();
}
