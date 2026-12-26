cmake_minimum_required(VERSION 3.25)

set(APP_VERSION "0.0.0-dev" CACHE STRING "Version shown by the application")
set(APP_ID "io.github.mmacierzanka.ha-computer-link")

project(ha-computer-link-tray LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)
if(NOT CMAKE_BUILD_TYPE)
    set(CMAKE_BUILD_TYPE RelWithDebInfo)
endif()

if(WIN32)
    set(CMAKE_INSTALL_BINDIR ".") # the service's program lies next to this one
endif()
include(GNUInstallDirs)
include(CTest)

# Svg isn't called directly: its image plugin renders the icons.
find_package(Qt6 6.8 REQUIRED COMPONENTS Core LinguistTools Network Svg Widgets)
qt_standard_project_setup(REQUIRES 6.8)

if(NOT MSVC)
    add_compile_options(-Wall -Wextra -Wpedantic -Wshadow)
endif()
add_compile_definitions(
    APP_ID="${APP_ID}"
    APP_VERSION="${APP_VERSION}"
    QT_NO_CAST_FROM_ASCII
    QT_NO_CAST_TO_ASCII
)

add_library(core OBJECT
    src/agentclient.cpp src/agentclient.h
    src/agentnetwork.h
    src/desktopnotification.h
    src/links.h
    src/messagearea.cpp src/messagearea.h
    src/notifications.cpp src/notifications.h
    src/pairingdialog.cpp src/pairingdialog.h
    src/servicecontrol.h
    src/settingswindow.cpp src/settingswindow.h
    src/singleinstance.h
    src/systemstab.cpp src/systemstab.h
    src/texts.cpp src/texts.h
    src/translations.cpp src/translations.h
    src/tray.cpp src/tray.h
    src/trayicon.h
)
target_include_directories(core PUBLIC src)
target_link_libraries(core PUBLIC Qt6::Network Qt6::Widgets)
qt_add_resources(core icons PREFIX /icons BASE data FILES
    data/${APP_ID}.svg
    # Unchanged from https://brand.github.com/foundations/logo, whose rules forbid other colors.
    data/GitHub_Invertocat_Black.svg
    data/GitHub_Invertocat_White.svg
)

# From the sources of both systems, because an update would otherwise remove the texts of the other one.
file(GLOB_RECURSE translated_sources CONFIGURE_DEPENDS src/*.cpp src/*.h)
qt_add_translations(TARGETS core
    TS_FILES translations/ha-computer-link_pl.ts
    RESOURCE_PREFIX /translations
    SOURCE_TARGETS core
    SOURCES ${translated_sources}
    INCLUDE_DIRECTORIES src
    LUPDATE_OPTIONS -locations none -no-obsolete
)

qt_add_executable(ha-computer-link-tray src/main.cpp)
target_link_libraries(ha-computer-link-tray PRIVATE core)

install(TARGETS ha-computer-link-tray)

if(LINUX)
    find_package(Qt6 6.8 REQUIRED COMPONENTS DBus)
    find_package(KF6Notifications 6.0 REQUIRED)
    find_package(KF6StatusNotifierItem 6.0 REQUIRED)
    target_sources(core PRIVATE
        src/linux/agentnetwork.cpp
        src/linux/desktop.h
        src/linux/desktopnotification.cpp
        src/linux/notificationtext.cpp src/linux/notificationtext.h
        src/linux/servicecontrol.cpp
        src/linux/serviceinfo.h
        src/linux/singleinstance.cpp
        src/linux/texts.cpp
        src/linux/trayicon.cpp
    )
    target_include_directories(core PUBLIC src/linux)
    target_link_libraries(core PUBLIC Qt6::DBus KF6::Notifications KF6::StatusNotifierItem)
    target_compile_definitions(ha-computer-link-tray PRIVATE DEFAULT_SOCKET="/run/ha-computer-link/agent.sock")

    install(FILES data/${APP_ID}.desktop DESTINATION ${CMAKE_INSTALL_DATADIR}/applications)
    install(FILES data/${APP_ID}-autostart.desktop
        DESTINATION ${CMAKE_INSTALL_FULL_SYSCONFDIR}/xdg/autostart
        RENAME ${APP_ID}.desktop)
    install(FILES data/${APP_ID}.svg DESTINATION ${CMAKE_INSTALL_DATADIR}/icons/hicolor/scalable/apps)
    install(FILES
        data/${APP_ID}-symbolic.svg
        data/${APP_ID}-offline-symbolic.svg
        DESTINATION ${CMAKE_INSTALL_DATADIR}/icons/hicolor/symbolic/apps)
    install(FILES data/ha-computer-link.notifyrc DESTINATION ${CMAKE_INSTALL_DATADIR}/knotifications6)
endif()

if(WIN32)
    target_sources(core PRIVATE
        src/windows/adminrequest.cpp src/windows/adminrequest.h
        src/windows/agentnetwork.cpp
        src/windows/desktopnotification.cpp
        src/windows/elevation.cpp src/windows/elevation.h
        src/windows/security.cpp src/windows/security.h
        src/windows/servicecontrol.cpp
        src/windows/serviceinfo.h
        src/windows/singleinstance.cpp
        src/windows/texts.cpp
        src/windows/toast.cpp src/windows/toast.h
        src/windows/trayicon.cpp
    )
    target_include_directories(core PUBLIC src/windows)
    target_link_libraries(core PUBLIC advapi32 ole32 shell32 runtimeobject windowsapp)
    target_compile_definitions(core PUBLIC
        NOMINMAX
        WIN32_LEAN_AND_MEAN
        [[DEFAULT_SOCKET="\\\\.\\pipe\\ProtectedPrefix\\Administrators\\ha-computer-link"]]
    )
    target_compile_options(core PUBLIC /W4 /utf-8)

    enable_language(RC)
    target_sources(ha-computer-link-tray PRIVATE src/windows/app.rc)
    # The numbers of the version without a suffix like -beta.1, four as Windows wants them.
    string(REGEX MATCH "^([0-9]+)\\.([0-9]+)\\.([0-9]+)" version_numbers "${APP_VERSION}")
    if(version_numbers)
        string(REPLACE "." "," version_numbers "${version_numbers}.0")
    else()
        set(version_numbers "0,0,0,0")
    endif()
    set_source_files_properties(src/windows/app.rc PROPERTIES
        COMPILE_DEFINITIONS "APP_VERSION_NUMBERS=${version_numbers}")
    set_target_properties(ha-computer-link-tray PROPERTIES WIN32_EXECUTABLE ON)

    # A directory that can be started as it is, with the libraries of Qt and Visual C++.
    set(CMAKE_INSTALL_SYSTEM_RUNTIME_DESTINATION ".")
    include(InstallRequiredSystemLibraries)
    qt_generate_deploy_app_script(TARGET ha-computer-link-tray OUTPUT_SCRIPT deploy_script
        DEPLOY_TOOL_OPTIONS --translations pl --svg --no-compiler-runtime --no-opengl-sw --no-system-d3d-compiler --no-system-dxc-compiler
    )
    install(SCRIPT ${deploy_script})
    # The installer registers it as the icon of the notifications.
    install(FILES data/${APP_ID}.png DESTINATION .)
endif()

if(BUILD_TESTING)
    add_subdirectory(tests)
endif()
