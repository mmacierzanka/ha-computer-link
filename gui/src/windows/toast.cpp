#include "toast.h"

#include <QRegularExpression>
#include <QXmlStreamWriter>

using namespace Qt::StringLiterals;

namespace
{
// Characters that XML can't contain would make Windows refuse the whole notification.
QString valid(const QString &text)
{
    static const QRegularExpression invalid(uR"([^\t\n\r\x{20}-\x{D7FF}\x{E000}-\x{FFFD}\x{10000}-\x{10FFFF}])"_s);
    return QString::fromUtf8(text.toUtf8()).remove(invalid); // the conversion sorts out incomplete surrogate pairs
}

// Windows takes a text in braces for the name of a value that comes separately. An invisible character (word joiner)
// prevents that.
QString plain(const QString &text)
{
    return text.startsWith(u'{') ? u'\u2060' + valid(text) : valid(text);
}
}

QString toastXml(const QString &id, const QString &title, const QString &text, DesktopNotification::Urgency urgency,
                 const QStringList &buttons)
{
    const bool critical = urgency == DesktopNotification::Urgency::Critical;
    QString xml;
    QXmlStreamWriter writer(&xml);
    writer.writeStartElement(u"toast"_s);
    writer.writeAttribute(u"launch"_s, id + u";click"_s);
    if (critical)
        writer.writeAttribute(u"scenario"_s, u"reminder"_s); // stays on the screen, but only if it has a button
    writer.writeStartElement(u"visual"_s);
    writer.writeStartElement(u"binding"_s);
    writer.writeAttribute(u"template"_s, u"ToastGeneric"_s);
    writer.writeTextElement(u"text"_s, plain(title));
    writer.writeTextElement(u"text"_s, plain(text));
    writer.writeEndElement();
    writer.writeEndElement();
    writer.writeStartElement(u"actions"_s);
    for (qsizetype i = 0; i < buttons.size(); ++i) {
        writer.writeEmptyElement(u"action"_s);
        writer.writeAttribute(u"content"_s, valid(buttons[i]));
        writer.writeAttribute(u"arguments"_s, id + u';' + QString::number(i));
    }
    if (critical && buttons.isEmpty()) { // Windows gives it a label in its own language
        writer.writeEmptyElement(u"action"_s);
        writer.writeAttribute(u"activationType"_s, u"system"_s);
        writer.writeAttribute(u"arguments"_s, u"dismiss"_s);
        writer.writeAttribute(u"content"_s, QString());
    }
    writer.writeEndElement();
    if (urgency == DesktopNotification::Urgency::Low) {
        writer.writeEmptyElement(u"audio"_s);
        writer.writeAttribute(u"silent"_s, u"true"_s);
    }
    writer.writeEndElement();
    return xml;
}
