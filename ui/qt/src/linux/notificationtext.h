#pragma once

#include <QString>

// Prepares texts for the notification servers, which don't agree on what they do with them.
namespace NotificationText
{
// Plain text for the body of a notification. `markup` tells whether the notification server knows markup.
QString escapedBody(const QString &text, bool markup);
// Plain text for a button of a notification. `mnemonics` tells whether the server turns “&” into a shortcut.
QString escapedLabel(QString label, bool mnemonics);
// The title of a notification that is sent or changed right away, never the same twice in a row.
QString distinctTitle(const QString &title);
}
