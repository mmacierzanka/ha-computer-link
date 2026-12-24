#pragma once

#include "desktopnotification.h"

// The XML of a toast, with a shortened text if Windows would refuse the whole one. A click passes `<id>;click` to the
// program, one on a button `<id>;<index>`.
QString toastXml(const QString &id, const QString &title, const QString &text, DesktopNotification::Urgency urgency,
                 const QStringList &buttons);
