#include "notificationtext.h"

using namespace Qt::StringLiterals;

QString NotificationText::escapedBody(const QString &text, bool markup)
{
    const QString escaped = text.toHtmlEscaped();
    // KNotification turns HTML into plain text for a server without markup. The style keeps the line breaks.
    return markup ? escaped : u"<div style=\"white-space: pre-wrap\">%1</div>"_s.arg(escaped);
}

QString NotificationText::escapedLabel(QString label, bool mnemonics)
{
    // Servers don't agree on the meaning of a label. Plasma shows it as HTML when it looks like it, even with pictures
    // from the network, and takes “&” for a shortcut, but only before a letter. An invisible character (word joiner)
    // after both prevents that and doesn't harm elsewhere.
    label.replace(u'&', u"&\u2060"_s).replace(u'<', u"<\u2060"_s);
    return mnemonics ? label.replace(u'&', u"&&"_s) : label;
}

QString NotificationText::distinctTitle(const QString &title)
{
    // Within a second, Plasma refuses a notification or an update that is the same as the last one, also when that one
    // is already closed. KNotification doesn't tell, and after an update it may be unable to change or close it. A
    // varying number of invisible characters (word joiners) prevents that. Three variants, because KNotification merges
    // quick changes, so a text may be sent again after two of them.
    static int variant = 0;
    variant = (variant + 1) % 3;
    return title + QString(variant, u'\u2060');
}
