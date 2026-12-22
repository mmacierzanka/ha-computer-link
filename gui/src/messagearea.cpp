#include "messagearea.h"

#include <QAccessible>
#include <QHBoxLayout>
#include <QLabel>
#include <QStyle>

QLabel *createValueLabel()
{
    auto *label = new QLabel;
    label->setTextFormat(Qt::PlainText);
    label->setWordWrap(true);
    QSizePolicy policy = label->sizePolicy(); // keeps the height-for-width flag
    policy.setHorizontalPolicy(QSizePolicy::Expanding);
    label->setSizePolicy(policy);
    label->setTextInteractionFlags(Qt::TextSelectableByMouse);
    return label;
}

void announce(QWidget *source, const QString &text)
{
    // Later, because a window that is just opening isn't visible to screen readers yet, not even in its show event.
    QMetaObject::invokeMethod(
        source,
        [source, text] {
            QAccessibleAnnouncementEvent announcement(source, text);
            QAccessible::updateAccessibility(&announcement);
        },
        Qt::QueuedConnection);
}

MessageArea::MessageArea(QWidget *parent)
    : QWidget(parent)
    , m_icon(new QLabel)
    , m_text(createValueLabel())
{
    auto *layout = new QHBoxLayout(this);
    layout->setContentsMargins({});
    layout->addWidget(m_icon, 0, Qt::AlignTop);
    layout->addWidget(m_text, 1);
    hide();
}

QString MessageArea::text() const
{
    return m_text->text();
}

void MessageArea::showMessage(Kind kind, const QString &text)
{
    const auto icon = kind == Information ? QStyle::SP_MessageBoxInformation : QStyle::SP_MessageBoxWarning;
    const int size = style()->pixelMetric(QStyle::PM_SmallIconSize);
    m_icon->setPixmap(style()->standardIcon(icon).pixmap(size));
    m_text->setText(text);
    show();
    announce(m_text, text);
}

void MessageArea::clear()
{
    m_text->clear();
    hide();
}
