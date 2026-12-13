cmake_minimum_required(VERSION 3.22.1)
project(mpv_bridge C)

add_library(mpv_bridge SHARED mpv_bridge.c)

# Enforce 16 KB ELF page alignment required by Android 15+ / Google Play.
target_link_options(mpv_bridge PRIVATE "-Wl,-z,max-page-size=16384")
